package backup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

var (
	ErrObjectMissing      error = r2Error(404)
	ErrObjectPrecondition error = r2Error(412)
	// ErrObjectDenied matches a rejected key, whether R2 answered 401 or 403.
	ErrObjectDenied error = errors.New("R2 rejected the credentials or permissions")
)

// ObjectStore shares the backup transport and signer. Keys are relative to
// the configured prefix. Callers own the bodies returned by Get.
type ObjectStore struct{ client *r2Client }

func OpenObjectStore(config R2Config) (*ObjectStore, error) {
	client, err := newR2(config)
	if err != nil {
		return nil, err
	}
	return &ObjectStore{client: client}, nil
}

func (s *ObjectStore) request(ctx context.Context, method, key string, headers http.Header, body io.Reader, size int64, digest string) (*http.Response, error) {
	key = s.client.prefix() + key
	if len(key) > 1024 || strings.ContainsAny(key, "\x00\r\n\\") || hasDotSegment(key) {
		return nil, errors.New("invalid R2 object key")
	}
	return s.client.request(ctx, method, key, "", headers, body, size, digest)
}

func (s *ObjectStore) Get(ctx context.Context, key string) (io.ReadCloser, http.Header, error) {
	response, err := s.request(ctx, http.MethodGet, key, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, nil, err
	}
	return response.Body, response.Header, nil
}

func (s *ObjectStore) Head(ctx context.Context, key string) (http.Header, error) {
	response, err := s.request(ctx, http.MethodHead, key, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, err
	}
	return response.Header, response.Body.Close()
}

func (s *ObjectStore) Put(ctx context.Context, key string, headers http.Header, body io.Reader, size int64, digest string) error {
	if size < 0 || size > maxObjectBytes || !hashPattern.MatchString(digest) {
		return errors.New("invalid R2 object size or digest")
	}
	response, err := s.request(ctx, http.MethodPut, key, headers, body, size, digest)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

func (s *ObjectStore) Delete(ctx context.Context, key, etag string) error {
	headers := make(http.Header)
	if etag != "" {
		headers.Set("If-Match", etag)
	}
	response, err := s.request(ctx, http.MethodDelete, key, headers, nil, 0, emptySHA256)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

type ListedObject struct {
	Name string
	ETag string
}

func (s *ObjectStore) List(ctx context.Context, prefix string) ([]ListedObject, error) {
	objects, err := s.client.listPrefix(ctx, s.client.prefix()+prefix, false)
	if err != nil {
		return nil, err
	}
	result := make([]ListedObject, 0, len(objects))
	for _, object := range objects {
		result = append(result, ListedObject{
			Name: strings.TrimPrefix(object.Key, s.client.prefix()),
			ETag: object.ETag,
		})
	}
	return result, nil
}
