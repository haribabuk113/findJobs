package storage

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ReferenceS3 writes JSON snapshots to the dedicated public reference bucket.
type ReferenceS3 struct {
	client *s3.Client
	bucket string
}

func NewReferenceS3(c S3Config) *ReferenceS3 {
	return &ReferenceS3{client: newS3Client(c), bucket: c.Bucket}
}

func (s *ReferenceS3) Hash(ctx context.Context, key string) (string, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key),
	})
	var status interface{ HTTPStatusCode() int }
	switch {
	case errors.As(err, &status) && status.HTTPStatusCode() == http.StatusNotFound:
		return "", nil
	case err != nil:
		return "", err
	default:
		return out.Metadata["sha256"], nil
	}
}

func (s *ReferenceS3) PutJSON(ctx context.Context, key, hash, cacheControl string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:       aws.String(s.bucket),
		Key:          aws.String(key),
		Body:         bytes.NewReader(data),
		ContentType:  aws.String("application/json; charset=utf-8"),
		CacheControl: aws.String(cacheControl),
		Metadata:     map[string]string{"sha256": hash},
	})
	return err
}
