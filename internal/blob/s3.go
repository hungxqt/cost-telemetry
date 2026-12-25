package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// S3API is the subset of the S3 client used by S3Store.
type S3API interface {
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, opts ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// S3Store stores objects in a bucket under a prefix. Encryption at rest comes
// from the bucket's default SSE-KMS configuration.
type S3Store struct {
	client S3API
	bucket string
	prefix string // "" or "a/b"
	// ExpectedOwner, when set, is sent as ExpectedBucketOwner so that a
	// request fails if the bucket changed hands.
	ExpectedOwner string
}

// NewS3 returns a store for loc, which must be an s3:// location.
func NewS3(client S3API, loc Location) (*S3Store, error) {
	if loc.Scheme != "s3" {
		return nil, fmt.Errorf("blob: %s is not an s3 location", loc)
	}
	return &S3Store{client: client, bucket: loc.Bucket, prefix: loc.Prefix}, nil
}

func (s *S3Store) key(k string) (string, error) {
	if err := ValidKey(k); err != nil {
		return "", err
	}
	if s.prefix == "" {
		return k, nil
	}
	return s.prefix + "/" + k, nil
}

func (s *S3Store) owner() *string {
	if s.ExpectedOwner == "" {
		return nil
	}
	return aws.String(s.ExpectedOwner)
}

// Get implements Store.
func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	k, err := s.key(key)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &k, ExpectedBucketOwner: s.owner()})
	if err != nil {
		var nsk *types.NoSuchKey
		if errors.As(err, &nsk) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, s.URI(key))
		}
		return nil, fmt.Errorf("blob: get %s: %w", s.URI(key), err)
	}
	return out.Body, nil
}

// Put implements Store. A single PutObject replaces the object atomically;
// objects up to 5 GB are supported, which bounds lake files.
func (s *S3Store) Put(ctx context.Context, key string, body io.ReadSeeker, size int64) error {
	k, err := s.key(key)
	if err != nil {
		return err
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &k, Body: body, ContentLength: aws.Int64(size),
		ExpectedBucketOwner: s.owner(),
	})
	if err != nil {
		return fmt.Errorf("blob: put %s: %w", s.URI(key), err)
	}
	return nil
}

// List implements Store.
func (s *S3Store) List(ctx context.Context, prefix string) ([]Object, error) {
	full := prefix
	if s.prefix != "" {
		full = s.prefix + "/" + prefix
	}
	var out []Object
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: &s.bucket, Prefix: &full, ExpectedBucketOwner: s.owner(),
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("blob: list %s: %w", s.URI(prefix), err)
		}
		for _, o := range page.Contents {
			k := aws.ToString(o.Key)
			if s.prefix != "" {
				k = strings.TrimPrefix(k, s.prefix+"/")
			}
			if strings.HasSuffix(k, "/") {
				continue // folder marker
			}
			out = append(out, Object{Key: k, Size: aws.ToInt64(o.Size)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Delete implements Store.
func (s *S3Store) Delete(ctx context.Context, key string) error {
	k, err := s.key(key)
	if err != nil {
		return err
	}
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &k, ExpectedBucketOwner: s.owner()})
	if err != nil {
		return fmt.Errorf("blob: delete %s: %w", s.URI(key), err)
	}
	return nil
}

// URI implements Store.
func (s *S3Store) URI(key string) string {
	if s.prefix == "" {
		return "s3://" + s.bucket + "/" + key
	}
	return "s3://" + s.bucket + "/" + s.prefix + "/" + key
}
