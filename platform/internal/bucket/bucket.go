// Package bucket stores objects in Amazon S3 or a service that is compatible with it.
package bucket

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// accessKeyID is the user name at a service of our own; its secret key comes from a file.
const accessKeyID = "terrarium"

type Bucket struct {
	client *s3.Client
	name   string
}

// Open does not connect. An empty endpoint means Amazon S3, with the temporary credentials in credentialsFile
// or, if that is empty, whatever the AWS SDK finds, such as the instance's role.
func Open(ctx context.Context, name, region, endpoint, secretKeyFile, credentialsFile string) (*Bucket, error) {
	opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
	if endpoint != "" {
		key, err := os.ReadFile(secretKeyFile)
		if err != nil {
			return nil, fmt.Errorf("storage key: %w", err)
		}
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(accessKeyID, strings.TrimSpace(string(key)), "")))
	} else if credentialsFile != "" {
		opts = append(opts, config.WithCredentialsProvider(fromFile(credentialsFile)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &Bucket{name: name, client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		// The caller compares the content with the checksum that it has recorded.
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		if endpoint != "" {
			o.BaseEndpoint, o.UsePathStyle = &endpoint, true
		}
	})}, nil
}

// fromFile reads what `aws sts assume-role --query Credentials` prints. The SDK asks again when the credentials
// have expired, and by then whoever writes the file has renewed them.
func fromFile(path string) aws.CredentialsProviderFunc {
	return func(context.Context) (aws.Credentials, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return aws.Credentials{}, err
		}
		var c struct {
			AccessKeyId, SecretAccessKey, SessionToken string
			Expiration                                 time.Time
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return aws.Credentials{}, fmt.Errorf("%s: %w", path, err)
		}
		return aws.Credentials{
			AccessKeyID: c.AccessKeyId, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken,
			CanExpire: true, Expires: c.Expiration,
		}, nil
	}
}

// Put stores an object in one request, so an interrupted upload leaves nothing behind. The service refuses
// content that does not match the checksum.
func (b *Bucket) Put(ctx context.Context, key string, content io.ReadSeeker, sha256 []byte) error {
	_, err := b.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &b.name, Key: &key, Body: content,
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ChecksumSHA256:    aws.String(base64.StdEncoding.EncodeToString(sha256)),
	})
	return brief(err)
}

// brief drops request ids and URLs: users see why a snapshot could not be stored or restored.
func brief(err error) error {
	var answer smithy.APIError
	var request *url.Error
	switch {
	case errors.As(err, &answer):
		return fmt.Errorf("the service answered %s: %s", answer.ErrorCode(), answer.ErrorMessage())
	case errors.As(err, &request):
		return request.Err
	}
	return err
}

// Get returns fs.ErrNotExist for a missing object. It does not check the content.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	out, err := b.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &b.name, Key: &key})
	var missing *types.NoSuchKey
	if errors.As(err, &missing) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, brief(err)
	}
	return out.Body, nil
}

// Delete is not an error for a missing object.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	_, err := b.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.name, Key: &key})
	return err
}

// Keys lists the objects whose key starts with prefix. It ends after an error.
func (b *Bucket) Keys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		pages := s3.NewListObjectsV2Paginator(b.client, &s3.ListObjectsV2Input{Bucket: &b.name, Prefix: &prefix})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				yield("", err)
				return
			}
			for _, o := range page.Contents {
				if !yield(aws.ToString(o.Key), nil) {
					return
				}
			}
		}
	}
}
