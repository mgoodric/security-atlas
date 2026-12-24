package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
)

// BackupObject describes one stored backup artifact in a Target.
type BackupObject struct {
	// Name is the artifact's logical name (the dump file name). It encodes
	// the backup timestamp so retention can select by recency without a
	// metadata round-trip.
	Name string
	// Size is the artifact size in bytes.
	Size int64
	// ModTime is when the artifact was written.
	ModTime time.Time
}

// Target is the pluggable backup destination (D3). One interface, two
// implementations: LocalTarget (default single-VM volume) and S3Target
// (off-host durability). Consistent with the evidence object-storage
// abstraction (internal/artifact).
type Target interface {
	// Kind reports "local" or "s3" for the status row (D8).
	Kind() string
	// Location identifies where artifacts are stored, for the status row. Two
	// replicas that see the same artifacts get the same value, and two that do
	// not get different ones. It is read from a marker stored beside the
	// artifacts, written on first use; call it only while holding the backup
	// lock.
	Location(ctx context.Context) (string, error)
	// Put streams an artifact (and its .sha256 sidecar) to name. write
	// produces the bytes; Put returns their count and sha256. The artifact
	// appears under name only after write returns nil and the bytes are
	// stored; on an error from write nothing is published. If storing fails
	// after that, Put removes whatever may have been stored, but cannot
	// promise it: a target it can no longer reach may keep a complete artifact.
	Put(ctx context.Context, name string, write func(io.Writer) error) (size int64, hash string, err error)
	// Get opens an artifact for reading. The caller closes it.
	Get(ctx context.Context, name string) (io.ReadCloser, error)
	// List enumerates backup artifacts (excludes .sha256 sidecars).
	List(ctx context.Context) ([]BackupObject, error)
	// Delete removes an artifact and its sidecar.
	Delete(ctx context.Context, name string) error
}

// sha256Suffix is the integrity-sidecar extension (D7).
const sha256Suffix = ".sha256"

// ErrNotFound is returned by a Target when an artifact does not exist.
var ErrNotFound = errors.New("backup: artifact not found")

// HashBytes returns the lowercase-hex sha256 of b (D7).
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ----- LocalTarget -----

// LocalTarget writes backups to a directory on a mounted volume (the
// single-VM self-host default).
type LocalTarget struct {
	dir string
}

// NewLocalTarget constructs a LocalTarget, creating the directory if needed.
func NewLocalTarget(dir string) (*LocalTarget, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("backup: local target dir is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: mkdir %s: %w", dir, err)
	}
	return &LocalTarget{dir: dir}, nil
}

// Kind implements Target.
func (t *LocalTarget) Kind() string { return "local" }

// Location implements Target. A path alone would not tell two pods' volumes
// apart, nor a hostname two pods sharing one.
func (t *LocalTarget) Location(context.Context) (string, error) {
	path := filepath.Join(t.dir, locationMarker)
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("backup: read location marker: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		id = uuid.NewString()
		// Renamed into place, so a crash never leaves a partial identifier.
		tmp := path + partialSuffix
		if err := os.WriteFile(tmp, []byte(id+"\n"), 0o600); err != nil {
			return "", fmt.Errorf("backup: write location marker: %w", err)
		}
		if err := os.Rename(tmp, path); err != nil {
			return "", fmt.Errorf("backup: write location marker: %w", err)
		}
	}
	return "local:" + id, nil
}

// Put streams the artifact to a temporary file, re-reads it to check the
// sha256, writes the sidecar, then renames the file into place. A failure at
// any step removes the temporary file, so a half-written dump never appears
// under an artifact name.
func (t *LocalTarget) Put(_ context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	if err := validateName(name); err != nil {
		return 0, "", err
	}
	t.removeStalePartials()

	tmp, err := os.CreateTemp(t.dir, "."+name+".*"+partialSuffix)
	if err != nil {
		return 0, "", fmt.Errorf("backup: create temp for %s: %w", name, err)
	}
	// After a successful rename there is nothing left to remove.
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()

	h := newHashCounter()
	if err := write(io.MultiWriter(tmp, h)); err != nil {
		return 0, "", fmt.Errorf("backup: write %s: %w", name, err)
	}
	if err := tmp.Sync(); err != nil {
		return 0, "", fmt.Errorf("backup: sync %s: %w", name, err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, "", fmt.Errorf("backup: rewind %s: %w", name, err)
	}
	stored := newHashCounter()
	if _, err := io.Copy(stored, tmp); err != nil {
		return 0, "", fmt.Errorf("backup: re-read %s: %w", name, err)
	}
	hash := h.sum()
	if got := stored.sum(); got != hash {
		return 0, "", fmt.Errorf("backup: %s on disk does not match what was written: wrote=%s read=%s", name, hash, got)
	}
	if err := tmp.Close(); err != nil {
		return 0, "", fmt.Errorf("backup: close %s: %w", name, err)
	}

	path := filepath.Join(t.dir, name)
	if err := os.WriteFile(path+sha256Suffix, []byte(hash+"\n"), 0o600); err != nil {
		_ = os.Remove(path + sha256Suffix)
		return 0, "", fmt.Errorf("backup: write sidecar %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(path + sha256Suffix)
		return 0, "", fmt.Errorf("backup: rename %s: %w", name, err)
	}
	return h.n, hash, nil
}

// removeStalePartials deletes temporary files left by a process that died
// mid-dump. Rotation never sees them, so without this they would pile up. The
// age check spares a file another writer is still filling.
func (t *LocalTarget) removeStalePartials() {
	matches, err := filepath.Glob(filepath.Join(t.dir, "."+namePrefix+"*"+partialSuffix))
	if err != nil {
		return
	}
	for _, m := range matches {
		if info, err := os.Stat(m); err == nil && time.Since(info.ModTime()) > stalePartialAge {
			_ = os.Remove(m)
		}
	}
}

// Get opens the artifact.
func (t *LocalTarget) Get(_ context.Context, name string) (io.ReadCloser, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(t.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("backup: read %s: %w", name, err)
	}
	return f, nil
}

// List enumerates backup artifacts (sidecars excluded).
func (t *LocalTarget) List(_ context.Context) ([]BackupObject, error) {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return nil, fmt.Errorf("backup: readdir: %w", err)
	}
	var out []BackupObject
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), sha256Suffix) || strings.HasSuffix(e.Name(), partialSuffix) || e.Name() == locationMarker {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, BackupObject{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime()})
	}
	sortByNameDesc(out)
	return out, nil
}

// Delete removes the artifact and its sidecar (best-effort on the sidecar).
func (t *LocalTarget) Delete(_ context.Context, name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	path := filepath.Join(t.dir, name)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup: delete %s: %w", name, err)
	}
	_ = os.Remove(path + sha256Suffix)
	return nil
}

// ----- S3Target -----

// S3API is the narrow S3 surface this package needs. The concrete
// *s3.Client satisfies it; the integration test points it at MinIO. Mirrors
// internal/artifact's seam.
type S3API interface {
	PutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	CreateMultipartUpload(ctx context.Context, params *s3.CreateMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(ctx context.Context, params *s3.UploadPartInput, optFns ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(ctx context.Context, params *s3.CompleteMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, params *s3.AbortMultipartUploadInput, optFns ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	ListObjectsV2(ctx context.Context, params *s3.ListObjectsV2Input, optFns ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	DeleteObject(ctx context.Context, params *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// S3Target writes backups to an S3-compatible bucket (off-host durability).
// Encryption at rest is the storage layer's responsibility (SSE / bucket
// policy) per the slice-432 runbook + threat-model I.
type S3Target struct {
	client S3API
	bucket string
	prefix string
}

// NewS3Target constructs an S3Target.
func NewS3Target(client S3API, bucket, prefix string) (*S3Target, error) {
	if client == nil {
		return nil, errors.New("backup: s3 client is required")
	}
	if strings.TrimSpace(bucket) == "" {
		return nil, errors.New("backup: s3 bucket is required")
	}
	return &S3Target{client: client, bucket: bucket, prefix: strings.TrimSuffix(prefix, "/")}, nil
}

// Kind implements Target.
func (t *S3Target) Kind() string { return "s3" }

func (t *S3Target) key(name string) string {
	if t.prefix == "" {
		return name
	}
	return t.prefix + "/" + name
}

// Location implements Target. Bucket and prefix alone would not tell apart two
// replicas pointed at different endpoints.
func (t *S3Target) Location(ctx context.Context) (string, error) {
	key := t.key(locationMarker)
	id, err := t.readMarker(ctx, key)
	var missing *types.NoSuchKey
	switch {
	case accessDenied(err):
		// What a missing key reads as to an identity that may not list the
		// bucket.
		return t.createMarker(ctx, key, err)
	case err != nil && !errors.As(err, &missing):
		// Not isS3NotFound: replacing the marker on a doubtful error would
		// orphan every backup recorded under the old one.
		return "", fmt.Errorf("backup: s3 read location marker: %w", err)
	}
	if id == "" {
		id = uuid.NewString()
		if err := t.putMarker(ctx, key, id, nil); err != nil {
			return "", fmt.Errorf("backup: s3 write location marker: %w", err)
		}
	}
	return t.location(id), nil
}

// readMarker returns the identifier the marker holds.
func (t *S3Target) readMarker(ctx context.Context, key string) (string, error) {
	out, err := t.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(t.bucket), Key: aws.String(key)})
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(out.Body, 128))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func (t *S3Target) location(id string) string { return "s3://" + t.bucket + "/" + t.prefix + "#" + id }

func (t *S3Target) putMarker(ctx context.Context, key, id string, ifNoneMatch *string) error {
	body := []byte(id + "\n")
	_, err := t.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(t.bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(body),
		ContentLength: aws.Int64(int64(len(body))),
		ContentType:   aws.String("text/plain"),
		IfNoneMatch:   ifNoneMatch,
	})
	return err
}

// createMarker writes the marker after reading it was refused. The write is
// conditional on there being none, which needs no permission to list and cannot
// replace one. A store without conditional writes has to show by listing that
// there is none. The marker is then read back, and that is the identifier: a
// write whose answer was lost and was retried is refused by its own marker. An
// identity that cannot read the marker fails here. On a store that ignores the
// condition it has by then replaced the marker, and does so on every run; the
// failure is what raises the alert. readErr is returned when there is no marker
// to read.
func (t *S3Target) createMarker(ctx context.Context, key string, readErr error) (string, error) {
	id := uuid.NewString()
	err := t.putMarker(ctx, key, id, aws.String("*"))
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "NotImplemented" && t.absent(ctx, key) {
		err = t.putMarker(ctx, key, id, nil)
	}
	if err != nil && (!errors.As(err, &api) || api.ErrorCode() != "PreconditionFailed") {
		return "", fmt.Errorf("backup: s3 read location marker: %w (writing one: %w)", readErr, err)
	}
	stored, err := t.readMarker(ctx, key)
	if err != nil {
		return "", fmt.Errorf("backup: s3 read location marker: %w", err)
	}
	if stored == "" {
		return "", fmt.Errorf("backup: s3 location marker %s is empty", key)
	}
	return t.location(stored), nil
}

func accessDenied(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "AccessDenied"
}

// listPrefix is the one prefix this target lists, so a policy that allows
// rotation allows every listing.
func (t *S3Target) listPrefix() *string {
	if t.prefix == "" {
		return nil
	}
	return aws.String(t.prefix + "/")
}

// absent reports whether a listing works and shows no object at key.
func (t *S3Target) absent(ctx context.Context, key string) bool {
	var token *string
	for {
		page, err := t.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(t.bucket),
			Prefix:            t.listPrefix(),
			ContinuationToken: token,
		})
		if err != nil {
			return false
		}
		for _, obj := range page.Contents {
			if aws.ToString(obj.Key) == key {
				return false
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			return true
		}
		token = page.NextContinuationToken
	}
}

// Put streams the artifact as a multipart upload, then writes the sidecar.
// S3 makes the object visible only on CompleteMultipartUpload, which is sent
// only after write returns nil; any failure aborts the upload. A request that
// publishes can succeed and lose its answer, so a failure from then on also
// deletes the object.
func (t *S3Target) Put(ctx context.Context, name string, write func(io.Writer) error) (int64, string, error) {
	if err := validateName(name); err != nil {
		return 0, "", err
	}
	up := &s3Upload{ctx: ctx, client: t.client, bucket: t.bucket, key: t.key(name)}
	committed := false
	defer func() {
		if !committed {
			up.abort()
		}
	}()

	h := newHashCounter()
	if err := write(io.MultiWriter(up, h)); err != nil {
		return 0, "", fmt.Errorf("backup: s3 put %s: %w", name, err)
	}
	if err := up.complete(); err != nil {
		committed = true // cleaned up here, abort before delete
		up.abort()
		return 0, "", fmt.Errorf("backup: s3 put %s: %w", name, errors.Join(err, t.discard(ctx, name)))
	}
	committed = true

	hash := h.sum()
	sidecar := []byte(hash + "\n")
	if _, err := t.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(t.bucket),
		Key:           aws.String(t.key(name) + sha256Suffix),
		Body:          bytes.NewReader(sidecar),
		ContentLength: aws.Int64(int64(len(sidecar))),
		ContentType:   aws.String("text/plain"),
	}); err != nil {
		return 0, "", fmt.Errorf("backup: s3 put sidecar %s: %w", name, errors.Join(err, t.discard(ctx, name)))
	}
	return h.n, hash, nil
}

// discard deletes an artifact whose run is recorded as failed, on its own
// context: a cancelled backup must still clean up.
func (t *S3Target) discard(ctx context.Context, name string) error {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3AbortTimeout)
	defer cancel()
	return t.Delete(dctx, name)
}

// Get opens the artifact.
func (t *S3Target) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	out, err := t.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(t.bucket),
		Key:    aws.String(t.key(name)),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("backup: s3 get %s: %w", name, err)
	}
	return out.Body, nil
}

// List enumerates backup artifacts under the prefix (sidecars excluded).
func (t *S3Target) List(ctx context.Context) ([]BackupObject, error) {
	prefix := t.listPrefix()
	var out []BackupObject
	var token *string
	for {
		page, err := t.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(t.bucket),
			Prefix:            prefix,
			ContinuationToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("backup: s3 list: %w", err)
		}
		for _, obj := range page.Contents {
			key := aws.ToString(obj.Key)
			if strings.HasSuffix(key, sha256Suffix) || key == t.key(locationMarker) {
				continue
			}
			name := key
			if t.prefix != "" {
				name = strings.TrimPrefix(key, t.prefix+"/")
			}
			bo := BackupObject{Name: name}
			if obj.Size != nil {
				bo.Size = *obj.Size
			}
			if obj.LastModified != nil {
				bo.ModTime = *obj.LastModified
			}
			out = append(out, bo)
		}
		if page.IsTruncated == nil || !*page.IsTruncated {
			break
		}
		token = page.NextContinuationToken
	}
	sortByNameDesc(out)
	return out, nil
}

// Delete removes the artifact + sidecar object.
func (t *S3Target) Delete(ctx context.Context, name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	if _, err := t.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(t.bucket),
		Key:    aws.String(t.key(name)),
	}); err != nil {
		return fmt.Errorf("backup: s3 delete %s: %w", name, err)
	}
	_, _ = t.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(t.bucket),
		Key:    aws.String(t.key(name) + sha256Suffix),
	})
	return nil
}

// ----- shared helpers -----

// locationMarker is the file, or object, holding a target's identifier.
const locationMarker = ".atlas-backup-location"

// partialSuffix marks a LocalTarget artifact that is still being written.
const partialSuffix = ".partial"

// stalePartialAge is how long a partial file must sit untouched before it is
// treated as abandoned.
const stalePartialAge = time.Hour

// hashCounter is an io.Writer that keeps the sha256 and length of a stream.
type hashCounter struct {
	h hash.Hash
	n int64
}

func newHashCounter() *hashCounter { return &hashCounter{h: sha256.New()} }

func (c *hashCounter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return c.h.Write(p)
}

func (c *hashCounter) sum() string { return hex.EncodeToString(c.h.Sum(nil)) }

// validateName rejects names that could traverse out of the target (path
// traversal guard — the writer always supplies a generated name, but the
// guard makes the contract explicit; threat-model S/I).
func validateName(name string) error {
	if name == "" {
		return errors.New("backup: artifact name is required")
	}
	if strings.ContainsAny(name, "/\\") || name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("backup: invalid artifact name %q", name)
	}
	return nil
}

func sortByNameDesc(objs []BackupObject) {
	sort.Slice(objs, func(i, j int) bool { return objs[i].Name > objs[j].Name })
}

func isS3NotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "nosuchkey") || strings.Contains(msg, "notfound") || strings.Contains(msg, "404")
}
