package backup

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	// s3PartSize is the one buffer an upload holds. S3 allows 10,000 parts,
	// so it also caps an artifact at about 156 GiB.
	s3PartSize = 16 << 20
	s3MaxParts = 10000
	// s3AbortTimeout bounds the cleanup of a failed upload.
	s3AbortTimeout = 30 * time.Second
)

// s3Upload is an io.Writer that sends what it is given as a multipart upload.
// Nothing is visible in the bucket until complete succeeds. A stream shorter
// than one part is sent as a single PutObject from complete.
type s3Upload struct {
	ctx    context.Context
	client S3API
	bucket string
	key    string

	buf   bytes.Buffer
	id    *string
	parts []types.CompletedPart
}

// Write implements io.Writer, uploading each full part as it fills.
func (u *s3Upload) Write(p []byte) (int, error) {
	written := len(p)
	// Size the part buffer once; letting it double on the way up would leave
	// garbage of the same order behind.
	u.buf.Grow(s3PartSize - u.buf.Len())
	for len(p) > 0 {
		n := min(len(p), s3PartSize-u.buf.Len())
		u.buf.Write(p[:n])
		p = p[n:]
		if u.buf.Len() == s3PartSize {
			if err := u.uploadPart(); err != nil {
				return written - len(p), err
			}
		}
	}
	return written, nil
}

func (u *s3Upload) uploadPart() error {
	if u.id == nil {
		out, err := u.client.CreateMultipartUpload(u.ctx, &s3.CreateMultipartUploadInput{
			Bucket:      aws.String(u.bucket),
			Key:         aws.String(u.key),
			ContentType: aws.String("application/sql"),
			// Declared here and on each part, with the parts' checksums
			// echoed at completion, as the SDK's own uploader does.
			ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
		})
		if err != nil {
			return fmt.Errorf("start multipart upload: %w", err)
		}
		u.id = out.UploadId
	}
	if len(u.parts) == s3MaxParts {
		return fmt.Errorf("artifact is larger than %d parts of %d bytes", s3MaxParts, s3PartSize)
	}
	num := aws.Int32(int32(len(u.parts) + 1)) //nolint:gosec // bounded by s3MaxParts
	out, err := u.client.UploadPart(u.ctx, &s3.UploadPartInput{
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
		Bucket:            aws.String(u.bucket),
		Key:               aws.String(u.key),
		UploadId:          u.id,
		PartNumber:        num,
		Body:              bytes.NewReader(u.buf.Bytes()),
		ContentLength:     aws.Int64(int64(u.buf.Len())),
	})
	if err != nil {
		return fmt.Errorf("upload part %d: %w", *num, err)
	}
	u.parts = append(u.parts, types.CompletedPart{
		ETag:              out.ETag,
		PartNumber:        num,
		ChecksumCRC32:     out.ChecksumCRC32,
		ChecksumCRC32C:    out.ChecksumCRC32C,
		ChecksumCRC64NVME: out.ChecksumCRC64NVME,
		ChecksumSHA1:      out.ChecksumSHA1,
		ChecksumSHA256:    out.ChecksumSHA256,
	})
	u.buf.Reset()
	return nil
}

// complete publishes the object.
func (u *s3Upload) complete() error {
	if u.id == nil {
		_, err := u.client.PutObject(u.ctx, &s3.PutObjectInput{
			Bucket:        aws.String(u.bucket),
			Key:           aws.String(u.key),
			Body:          bytes.NewReader(u.buf.Bytes()),
			ContentLength: aws.Int64(int64(u.buf.Len())),
			ContentType:   aws.String("application/sql"),
		})
		return err
	}
	if u.buf.Len() > 0 {
		if err := u.uploadPart(); err != nil {
			return err
		}
	}
	if _, err := u.client.CompleteMultipartUpload(u.ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(u.bucket),
		Key:             aws.String(u.key),
		UploadId:        u.id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: u.parts},
	}); err != nil {
		return fmt.Errorf("complete multipart upload: %w", err)
	}
	return nil
}

// abort discards the uploaded parts. Best-effort, and on its own context so a
// cancelled backup still cleans up. Parts left behind are never visible as an
// artifact; a bucket lifecycle rule for incomplete uploads reclaims them.
func (u *s3Upload) abort() {
	if u.id == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), s3AbortTimeout)
	defer cancel()
	_, _ = u.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(u.bucket),
		Key:      aws.String(u.key),
		UploadId: u.id,
	})
}
