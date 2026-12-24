// Package s3 stores objects in a bucket of an S3-compatible service.
package s3

import (
	"context"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/pkg/errors"
)

// Kind is the name of this connector in a storage location.
const Kind = "s3"

// Options configures the connector.
type Options struct {
	// Endpoint is the host, with its port if any, without a scheme.
	Endpoint string
	Bucket   string
	// Prefix is an optional key prefix everything is kept under, so that a
	// bucket can be shared with something else.
	Prefix    string
	AccessKey string
	SecretKey string
	Region    string
	// Secure selects HTTPS.
	Secure bool
	// Transport replaces the default transport of the client. The
	// connector then never follows a redirect either way: the client of
	// minio-go returns a redirect as an error.
	Transport http.RoundTripper
}

// Connector implements port.Connector on a bucket.
type Connector struct {
	client *minio.Client
	bucket string
	prefix string
}

// New opens a connector on an existing bucket. It does not create the bucket
// nor reach the service: the credentials of a storage location usually have
// no right to do the former, and the latter would make opening a location
// fail on a passing outage.
func New(opts Options) (*Connector, error) {
	if opts.Endpoint == "" {
		return nil, errors.Wrap(port.ErrInvalid, "the s3 connector needs an endpoint")
	}

	if opts.Bucket == "" {
		return nil, errors.Wrap(port.ErrInvalid, "the s3 connector needs a bucket")
	}

	prefix := strings.Trim(opts.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}

	client, err := minio.New(opts.Endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(opts.AccessKey, opts.SecretKey, ""),
		Secure:    opts.Secure,
		Region:    opts.Region,
		Transport: opts.Transport,
	})
	if err != nil {
		return nil, errors.Wrap(port.ErrInvalid, "invalid s3 connector options")
	}

	return &Connector{client: client, bucket: opts.Bucket, prefix: prefix}, nil
}

func (c *Connector) object(key string) (string, error) {
	if err := storage.CheckKey(key); err != nil {
		return "", err
	}

	return c.prefix + key, nil
}

func isNotFound(err error) bool {
	response := minio.ToErrorResponse(err)

	// A HEAD answer has no body: the status is then all there is to tell a
	// missing object apart. A missing bucket is a configuration error and
	// must not be mistaken for a missing object.
	if response.Code == "NoSuchBucket" {
		return false
	}

	return response.Code == "NoSuchKey" || response.StatusCode == http.StatusNotFound
}

func notFound(err error) error {
	if isNotFound(err) {
		return errors.WithStack(port.ErrNotFound)
	}

	return errors.WithStack(err)
}

// Read stats the object before returning it: GetObject sends nothing until
// the first read, and the contract wants ErrNotFound from this call.
func (c *Connector) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	name, err := c.object(key)
	if err != nil {
		return nil, err
	}

	object, err := c.client.GetObject(ctx, c.bucket, name, minio.GetObjectOptions{})
	if err != nil {
		return nil, notFound(err)
	}

	if _, err := object.Stat(); err != nil {
		_ = object.Close()

		return nil, notFound(err)
	}

	return object, nil
}

func (c *Connector) Stat(ctx context.Context, key string) (int64, error) {
	name, err := c.object(key)
	if err != nil {
		return 0, err
	}

	info, err := c.client.StatObject(ctx, c.bucket, name, minio.StatObjectOptions{})
	if err != nil {
		return 0, notFound(err)
	}

	return info.Size, nil
}

// WriteProvisional relies on S3 itself for atomicity: an object only appears
// once its upload completes, so an interrupted write leaves the previous
// object.
func (c *Connector) WriteProvisional(ctx context.Context, key string, content io.Reader) error {
	name, err := c.object(key)
	if err != nil {
		return err
	}

	if _, err := c.client.PutObject(ctx, c.bucket, name, content, -1, minio.PutObjectOptions{}); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// Commit copies then removes, S3 having no rename. The copy is atomic for a
// reader of the final key, which is what the contract asks; a crash between
// the two steps leaves the provisional object behind, and replaying the
// Commit finishes the job.
func (c *Connector) Commit(ctx context.Context, provisionalKey, key string) error {
	source, err := c.object(provisionalKey)
	if err != nil {
		return err
	}

	target, err := c.object(key)
	if err != nil {
		return err
	}

	_, err = c.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: c.bucket, Object: target},
		minio.CopySrcOptions{Bucket: c.bucket, Object: source},
	)
	if err != nil {
		if !isNotFound(err) {
			return errors.WithStack(err)
		}

		// Already committed by an earlier, interrupted attempt?
		if _, statErr := c.Stat(ctx, key); statErr != nil {
			return statErr
		}

		return nil
	}

	if err := c.client.RemoveObject(ctx, c.bucket, source, minio.RemoveObjectOptions{}); err != nil && !isNotFound(err) {
		return errors.WithStack(err)
	}

	return nil
}

func (c *Connector) Delete(ctx context.Context, key string) error {
	name, err := c.object(key)
	if err != nil {
		return err
	}

	if err := c.client.RemoveObject(ctx, c.bucket, name, minio.RemoveObjectOptions{}); err != nil && !isNotFound(err) {
		return errors.WithStack(err)
	}

	return nil
}

func (c *Connector) DeletePrefix(ctx context.Context, prefix string) error {
	if err := storage.CheckPrefix(prefix); err != nil {
		return err
	}

	found, err := c.list(ctx, prefix)
	if err != nil {
		return err
	}

	for _, object := range found {
		if err := c.client.RemoveObject(ctx, c.bucket, object.Key, minio.RemoveObjectOptions{}); err != nil && !isNotFound(err) {
			return errors.WithStack(err)
		}
	}

	return nil
}

func (c *Connector) List(ctx context.Context, prefix string) ([]string, error) {
	objects, err := c.Scan(ctx, prefix)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(objects))
	for _, object := range objects {
		keys = append(keys, object.Key)
	}

	return keys, nil
}

func (c *Connector) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckScanPrefix(prefix); err != nil {
		return nil, err
	}

	found, err := c.list(ctx, prefix)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}

	objects := make([]port.ObjectInfo, 0, len(found))
	for _, object := range found {
		objects = append(objects, port.ObjectInfo{Key: strings.TrimPrefix(object.Key, c.prefix), Size: object.Size, Tag: object.ETag})
	}

	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	return objects, err
}

// list returns the objects under a prefix, named with the configured
// prefix. The caller checked the prefix. An error comes with what was found
// before it.
func (c *Connector) list(ctx context.Context, prefix string) ([]minio.ObjectInfo, error) {
	// Leaving the loop early must stop the goroutine that feeds the channel.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var found []minio.ObjectInfo

	objects := c.client.ListObjects(ctx, c.bucket, minio.ListObjectsOptions{Prefix: c.prefix + prefix, Recursive: true})
	for object := range objects {
		if object.Err != nil {
			return found, errors.WithStack(object.Err)
		}

		found = append(found, object)
	}

	// The client may close the channel without an error when the context ends:
	// a list cut short must not look whole.
	if err := ctx.Err(); err != nil {
		return found, errors.WithStack(err)
	}

	return found, nil
}

var _ port.Connector = &Connector{}

// Definition describes this connector to the factory.
func Definition() storage.Kind {
	return storage.Kind{
		Name: Kind,
		Fields: []storage.Field{
			{Key: "endpoint", Label: "Point d'accès (hôte:port)", Required: true},
			{Key: "bucket", Label: "Bucket", Required: true},
			{Key: "prefix", Label: "Préfixe réservé à lightness", ReadLabel: "Préfixe à lire"},
			{Key: "region", Label: "Région"},
			{Key: "secure", Label: "HTTPS (true ou false)", AdminOnly: true},
			{Key: "access_key", Label: "Clé d'accès", Secret: true, Required: true},
			{Key: "secret_key", Label: "Clé secrète", Secret: true, Required: true},
		},
		Open: func(config map[string]string, client *http.Client) (port.Connector, error) {
			opts := Options{
				Endpoint:  config["endpoint"],
				Bucket:    config["bucket"],
				Prefix:    config["prefix"],
				Region:    config["region"],
				Secure:    config["secure"] != "false",
				AccessKey: config["access_key"],
				SecretKey: config["secret_key"],
			}

			// A given client is the guarded one of a personal location:
			// always HTTPS, through its transport.
			if client != nil {
				opts.Secure = true
				opts.Transport = client.Transport
			}

			return New(opts)
		},
		Personal: true,
	}
}
