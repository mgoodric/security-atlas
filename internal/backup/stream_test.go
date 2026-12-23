package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func collect(r io.Reader) ([]string, error) {
	var out []string
	err := splitSQL(r, func(stmt []byte) error {
		out = append(out, string(stmt))
		return nil
	})
	return out, err
}

// The dump text here is what Dump has written since slice 510, so existing
// backup files must split into exactly these statements.
func TestSplitSQL(t *testing.T) {
	t.Parallel()
	want := []string{
		`DROP TYPE IF EXISTS "k" CASCADE;`,
		`CREATE TYPE "k" AS ENUM ('a;b', E'c\\;d', 'e''f');`,
		"CREATE TABLE \"we\"\"ird;t\" (\n    \"c\" text\n);",
		"INSERT INTO \"t\" (\"c\") VALUES ('line1;\nline2 -- not a comment\n''quoted'';');",
		`INSERT INTO "t" ("c") VALUES (E'back\\slash\'; still inside'';x\\');`,
		`INSERT INTO "t" ("c") VALUES ('\xdead'::bytea);`,
		`INSERT INTO "t" ("c") VALUES (-1);`,
		`INSERT INTO "t" ("c") VALUES ('{"a":"b;\"c"}'::jsonb);`,
	}
	dump := "-- security-atlas automated logical backup (slice 510)\n" +
		"-- self-contained: schema (DDL) + data; replay into an empty DB.\n" +
		strings.Join(want, "\n") + "\n"

	for name, r := range map[string]io.Reader{
		"whole":   strings.NewReader(dump),
		"by byte": iotest.OneByteReader(strings.NewReader(dump)),
	} {
		got, err := collect(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("%s: got %q", name, got)
		}
	}
}

func TestSplitSQLRejectsIncompleteInput(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`INSERT INTO "t" VALUES (1)`,
		`INSERT INTO "t" VALUES ('a;`,
		`INSERT INTO "t" VALUES (E'a\`,
	} {
		if _, err := collect(strings.NewReader(in)); err == nil {
			t.Errorf("splitSQL(%q) = nil error", in)
		}
	}
	broken := io.MultiReader(strings.NewReader("SELECT 1;\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := collect(broken); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("broken read: err = %v, want ErrUnexpectedEOF", err)
	}
}

// halfway writes part of a dump and then fails with an error that wraps EOF,
// as a dropped database connection does.
func halfway(n int) func(io.Writer) error {
	return func(w io.Writer) error {
		if _, err := w.Write(bytes.Repeat([]byte("x"), n)); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
}

func bytesOf(b []byte) func(io.Writer) error {
	return func(w io.Writer) error { _, err := w.Write(b); return err }
}

func TestLocalPutPublishesOnlyCompleteArtifacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target, err := NewLocalTarget(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := ArtifactName(time.Now())

	if _, _, err := target.Put(ctx, name, halfway(1<<20)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Put err = %v", err)
	}
	if left, _ := os.ReadDir(target.dir); len(left) != 0 {
		t.Fatalf("failed Put left files behind: %v", left)
	}

	size, hash, err := target.Put(ctx, name, func(w io.Writer) error {
		if objs, _ := target.List(ctx); len(objs) != 0 {
			t.Errorf("artifact listed while still being written: %v", objs)
		}
		return bytesOf([]byte("abc"))(w)
	})
	if err != nil || size != 3 || hash != HashBytes([]byte("abc")) {
		t.Fatalf("Put = %d %s %v", size, hash, err)
	}
	sidecar, err := os.ReadFile(filepath.Join(target.dir, name+sha256Suffix))
	if err != nil || string(sidecar) != hash+"\n" {
		t.Fatalf("sidecar = %q %v", sidecar, err)
	}
	body, err := target.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	if got, _ := io.ReadAll(body); string(got) != "abc" {
		t.Fatalf("Get = %q", got)
	}
}

func TestLocalPutRemovesOnlyStalePartials(t *testing.T) {
	t.Parallel()
	target, err := NewLocalTarget(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(target.dir, "."+namePrefix+"old.sql.1"+partialSuffix)
	live := filepath.Join(target.dir, "."+namePrefix+"new.sql.2"+partialSuffix)
	for _, p := range []string{stale, live} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * stalePartialAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := target.Put(context.Background(), "a.sql", bytesOf([]byte("a"))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale partial not removed: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("live partial removed: %v", err)
	}
}

// fakeS3 records the upload calls. Unused S3API methods panic.
type fakeS3 struct {
	S3API
	listErr     error
	readable    bool
	condErr     error
	listed      []string
	getErr      error
	calls       []string
	uploaded    bytes.Buffer
	failPart    bool
	failSidecar bool
	// loseAnswer stores the object and then fails, as a dropped response does.
	loseAnswer bool
	partCount  int
	completed  []types.CompletedPart
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if aws.ToString(in.IfNoneMatch) == "*" {
		f.calls = append(f.calls, "put-if-absent "+*in.Key)
		return &s3.PutObjectOutput{}, f.condErr
	}
	f.calls = append(f.calls, "put "+*in.Key)
	if f.failSidecar && strings.HasSuffix(*in.Key, sha256Suffix) {
		return nil, errors.New("sidecar refused")
	}
	if !strings.HasSuffix(*in.Key, sha256Suffix) {
		_, _ = io.Copy(&f.uploaded, in.Body)
		if f.loseAnswer {
			return nil, errors.New("answer lost")
		}
	}
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	f.calls = append(f.calls, "create")
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String("u")}, nil
}

func (f *fakeS3) UploadPart(_ context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	f.calls = append(f.calls, "part")
	if f.failPart {
		return nil, errors.New("part refused")
	}
	_, _ = io.Copy(&f.uploaded, in.Body)
	f.partCount++
	n := strconv.Itoa(f.partCount)
	return &s3.UploadPartOutput{ETag: aws.String("etag" + n), ChecksumCRC32: aws.String("crc" + n)}, nil
}

func (f *fakeS3) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.completed = in.MultipartUpload.Parts
	f.calls = append(f.calls, "complete")
	if f.loseAnswer {
		return nil, errors.New("answer lost")
	}
	return &s3.CompleteMultipartUploadOutput{}, nil
}

func (f *fakeS3) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	f.calls = append(f.calls, "delete "+*in.Key)
	return &s3.DeleteObjectOutput{}, nil
}

func (f *fakeS3) AbortMultipartUpload(ctx context.Context, _ *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.calls = append(f.calls, "abort")
	return &s3.AbortMultipartUploadOutput{}, ctx.Err()
}

func TestS3Put(t *testing.T) {
	t.Parallel()
	big := bytes.Repeat([]byte("0123456789abcdef"), (2*s3PartSize+5)/16+1)
	cases := []struct {
		name     string
		write    func(io.Writer) error
		failPart bool
		wantErr  bool
		want     string
	}{
		{"small", bytesOf([]byte("abc")), false, false, "put a.sql,put a.sql.sha256"},
		{"multipart", bytesOf(big), false, false, "create,part,part,part,complete,put a.sql.sha256"},
		{"small dump fails", halfway(3), false, true, ""},
		{"dump fails after a part", halfway(s3PartSize + 1), false, true, "create,part,abort"},
		{"part upload fails", bytesOf(big), true, true, "create,part,abort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeS3{failPart: tc.failPart}
			target, err := NewS3Target(fake, "b", "")
			if err != nil {
				t.Fatal(err)
			}
			size, hash, err := target.Put(context.Background(), "a.sql", tc.write)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if got := strings.Join(fake.calls, ","); got != tc.want {
				t.Fatalf("calls = %s, want %s", got, tc.want)
			}
			if !tc.wantErr && (size != int64(fake.uploaded.Len()) || hash != HashBytes(fake.uploaded.Bytes())) {
				t.Fatalf("size/hash do not match the uploaded bytes")
			}
			for i, p := range fake.completed {
				n := strconv.Itoa(i + 1)
				if *p.PartNumber != int32(i+1) || *p.ETag != "etag"+n || aws.ToString(p.ChecksumCRC32) != "crc"+n {
					t.Fatalf("completed part %d = %d %s %s", i, *p.PartNumber, *p.ETag, aws.ToString(p.ChecksumCRC32))
				}
			}
		})
	}
}

func TestS3PutRemovesArtifactWhenSidecarFails(t *testing.T) {
	t.Parallel()
	fake := &fakeS3{failSidecar: true}
	target, err := NewS3Target(fake, "b", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := target.Put(context.Background(), "a.sql", bytesOf([]byte("abc"))); err == nil {
		t.Fatal("want an error")
	}
	want := "put a.sql,put a.sql.sha256,delete a.sql,delete a.sql.sha256"
	if got := strings.Join(fake.calls, ","); got != want {
		t.Fatalf("calls = %s, want %s", got, want)
	}
}

func TestS3PutRemovesArtifactWhenTheAnswerIsLost(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body []byte
		want string
	}{
		"single put": {[]byte("abc"), "put a.sql,delete a.sql,delete a.sql.sha256"},
		"multipart": {
			bytes.Repeat([]byte("x"), s3PartSize+1),
			"create,part,part,complete,abort,delete a.sql,delete a.sql.sha256",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeS3{loseAnswer: true}
			target, err := NewS3Target(fake, "b", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := target.Put(context.Background(), "a.sql", bytesOf(tc.body)); err == nil {
				t.Fatal("want an error")
			}
			if got := strings.Join(fake.calls, ","); got != tc.want {
				t.Fatalf("calls = %s, want %s", got, tc.want)
			}
		})
	}
}

// A directory at the sidecar path makes the sidecar write fail.
func TestLocalPutLeavesNoSidecarWhenItsWriteFails(t *testing.T) {
	t.Parallel()
	target, err := NewLocalTarget(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(target.dir, "a.sql"+sha256Suffix), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := target.Put(context.Background(), "a.sql", bytesOf([]byte("a"))); err == nil {
		t.Fatal("want an error")
	}
	if left, _ := os.ReadDir(target.dir); len(left) != 0 {
		t.Fatalf("failed Put left files behind: %v", left)
	}
}

// A marker is written only when the target says there is none, or when the
// write itself can only succeed if there is none. Replacing it would orphan
// every backup recorded under the old one.
func TestS3LocationWritesTheMarkerOnlyWhenMissing(t *testing.T) {
	t.Parallel()
	const key = "p/.atlas-backup-location"
	code := func(c string) error { return &smithy.GenericAPIError{Code: c} }
	denied := code("AccessDenied")
	get, put, cput, list := "get "+key, "put "+key, "put-if-absent "+key, "list p/"
	cases := map[string]struct {
		getErr, condErr, listErr error
		listed                   []string
		readable                 bool
		want                     []string
		fails                    bool
	}{
		"missing": {getErr: &types.NoSuchKey{}, want: []string{get, put}},
		// A transient error is not evidence, and "404" must not read as
		// not found.
		"other error": {getErr: errors.New("reset, request id 404"), want: []string{get}, fails: true},
		// Without s3:ListBucket a missing key reads as refused.
		"refused, absent": {getErr: denied, readable: true, want: []string{get, cput, get}},
		// The SDK retried a write whose answer was lost, and the retry is
		// refused by what the first one wrote.
		"refused, own write retried": {getErr: denied, condErr: code("PreconditionFailed"), readable: true, want: []string{get, cput, get}},
		// A store that ignores the condition, and an identity that cannot
		// read: without the read back, every run would write a new marker.
		"refused, unreadable":         {getErr: denied, want: []string{get, cput, get}, fails: true},
		"refused, present":            {getErr: denied, condErr: code("PreconditionFailed"), want: []string{get, cput, get}, fails: true},
		"no conditional put, absent":  {getErr: denied, condErr: code("NotImplemented"), listed: []string{"p/a.sql"}, readable: true, want: []string{get, cput, list, put, get}},
		"no conditional put, present": {getErr: denied, condErr: code("NotImplemented"), listed: []string{key}, want: []string{get, cput, list}, fails: true},
		"no conditional put or list":  {getErr: denied, condErr: code("NotImplemented"), listErr: denied, want: []string{get, cput, list}, fails: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeS3{getErr: tc.getErr, condErr: tc.condErr, listErr: tc.listErr, listed: tc.listed, readable: tc.readable}
			target, err := NewS3Target(fake, "b", "p")
			if err != nil {
				t.Fatal(err)
			}
			_, err = target.Location(context.Background())
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v", err)
			}
			if got, want := strings.Join(fake.calls, ","), strings.Join(tc.want, ","); got != want {
				t.Fatalf("calls = %s, want %s", got, want)
			}
		})
	}
}

// GetObject fails with getErr until something has been written, if what is
// written can be read.
func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	wrote := len(f.calls) > 0 && strings.HasPrefix(f.calls[len(f.calls)-1], "put")
	f.calls = append(f.calls, "get "+*in.Key)
	if f.readable && wrote {
		return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("stored-id\n"))}, nil
	}
	return nil, f.getErr
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	f.calls = append(f.calls, "list "+*in.Prefix)
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := &s3.ListObjectsV2Output{}
	for _, key := range f.listed {
		out.Contents = append(out.Contents, types.Object{Key: aws.String(key)})
	}
	return out, nil
}
