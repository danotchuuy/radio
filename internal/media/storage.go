package media

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// ErrObjectNotFound is returned by Storage.Head and Storage.Get for a key
// that holds nothing.
var ErrObjectNotFound = errors.New("media: object not found")

// ErrStorageNotConfigured is returned by every call when the R2 settings are
// absent, so the rest of the application still starts in development.
var ErrStorageNotConfigured = errors.New("media: object storage is not configured")

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Size        int64
	ContentType string
	ETag        string
	Metadata    map[string]string // user metadata, lower-case keys
}

// PutSpec fixes what a presigned upload may contain. All three are part of the
// signature: an upload with another type, another length or other metadata is
// refused by the bucket.
type PutSpec struct {
	ContentType string
	Size        int64
	Metadata    map[string]string
}

// Storage is the object store behind uploads and conversion: Cloudflare R2 in
// production, a fake in tests. Keys are relative to the one bucket.
type Storage interface {
	// PresignPut returns a URL that accepts one PUT of exactly spec, and the
	// headers the client must send with it.
	PresignPut(ctx context.Context, key string, spec PutSpec, expires time.Duration) (url string, headers map[string]string, err error)
	Head(ctx context.Context, key string) (ObjectInfo, error)
	// Get streams an object. The caller closes the reader.
	Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)
	// Put stores body, which must be size bytes long.
	Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error
	Delete(ctx context.Context, key string) error
	// DeletePrefix removes every object whose key starts with prefix.
	DeletePrefix(ctx context.Context, prefix string) error
}

type s3Storage struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
}

// NewR2Storage talks to R2 (or any S3-compatible store) at endpoint.
func NewR2Storage(endpoint, accessKeyID, secretAccessKey, bucket string) Storage {
	client := s3.New(s3.Options{
		Region:       "auto", // R2 ignores the region but the signer needs one
		BaseEndpoint: aws.String(endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(accessKeyID, secretAccessKey, ""),
		UsePathStyle: true,
		// R2 does not implement the newer default CRC checksums; without these
		// the SDK adds checksum parameters that also end up in presigned URLs.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &s3Storage{client: client, presign: s3.NewPresignClient(client), bucket: bucket}
}

func (s *s3Storage) PresignPut(ctx context.Context, key string, spec PutSpec, expires time.Duration) (string, map[string]string, error) {
	req, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		ContentType:   aws.String(spec.ContentType),
		ContentLength: aws.Int64(spec.Size),
		Metadata:      spec.Metadata,
	}, s3.WithPresignExpires(expires))
	if err != nil {
		return "", nil, err
	}
	// Content-Length is signed, and a browser sets it from the body itself.
	// Host is implied by the URL. Everything else signed must be sent.
	headers := map[string]string{}
	for name, values := range req.SignedHeader {
		switch http.CanonicalHeaderKey(name) {
		case "Host", "Content-Length":
			continue
		}
		if len(values) > 0 {
			headers[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	return req.URL, headers, nil
}

func (s *s3Storage) Head(ctx context.Context, key string) (ObjectInfo, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return ObjectInfo{}, mapS3Error(err)
	}
	return ObjectInfo{
		Size:        aws.ToInt64(out.ContentLength),
		ContentType: aws.ToString(out.ContentType),
		ETag:        aws.ToString(out.ETag),
		Metadata:    out.Metadata,
	}, nil
}

func (s *s3Storage) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, ObjectInfo{}, mapS3Error(err)
	}
	return out.Body, ObjectInfo{
		Size:        aws.ToInt64(out.ContentLength),
		ContentType: aws.ToString(out.ContentType),
		ETag:        aws.ToString(out.ETag),
		Metadata:    out.Metadata,
	}, nil
}

func (s *s3Storage) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          body,
		ContentLength: aws.Int64(size),
		ContentType:   aws.String(contentType),
	})
	return err
}

func (s *s3Storage) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	return err
}

func (s *s3Storage) DeletePrefix(ctx context.Context, prefix string) error {
	if prefix == "" {
		return errors.New("media: refusing to delete an empty prefix")
	}
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			if err := s.Delete(ctx, aws.ToString(obj.Key)); err != nil {
				return err
			}
		}
	}
	return nil
}

func mapS3Error(err error) error {
	var nsk *s3types.NoSuchKey
	var nf *s3types.NotFound
	if errors.As(err, &nsk) || errors.As(err, &nf) {
		return ErrObjectNotFound
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return ErrObjectNotFound
		}
	}
	return err
}

// unconfiguredStorage stands in when R2 settings are absent.
type unconfiguredStorage struct{}

func (unconfiguredStorage) PresignPut(context.Context, string, PutSpec, time.Duration) (string, map[string]string, error) {
	return "", nil, ErrStorageNotConfigured
}
func (unconfiguredStorage) Head(context.Context, string) (ObjectInfo, error) {
	return ObjectInfo{}, ErrStorageNotConfigured
}
func (unconfiguredStorage) Get(context.Context, string) (io.ReadCloser, ObjectInfo, error) {
	return nil, ObjectInfo{}, ErrStorageNotConfigured
}
func (unconfiguredStorage) Put(context.Context, string, io.Reader, int64, string) error {
	return ErrStorageNotConfigured
}
func (unconfiguredStorage) Delete(context.Context, string) error { return ErrStorageNotConfigured }
func (unconfiguredStorage) DeletePrefix(context.Context, string) error {
	return ErrStorageNotConfigured
}
