package testutil

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Bucket is an in-memory orchestration.Bucket.
type Bucket struct {
	// PutErr, if set, is consulted after an upload has been read and before it is stored.
	PutErr func() error
	// GetErr, if set, fails every download.
	GetErr error

	mu      sync.Mutex
	objects map[string][]byte
}

func (b *Bucket) Put(_ context.Context, key string, content io.ReadSeeker, _ []byte) error {
	data, err := io.ReadAll(content)
	if err == nil && b.PutErr != nil {
		err = b.PutErr()
	}
	if err == nil {
		b.Set(key, data)
	}
	return err
}

func (b *Bucket) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.GetErr != nil {
		return nil, b.GetErr
	}
	data, ok := b.objects[key]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (b *Bucket) Delete(_ context.Context, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.objects, key)
	return nil
}

func (b *Bucket) Keys(_ context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for _, key := range b.All() {
			if strings.HasPrefix(key, prefix) && !yield(key, nil) {
				return
			}
		}
	}
}

// Set stores an object.
func (b *Bucket) Set(key string, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.objects == nil {
		b.objects = map[string][]byte{}
	}
	b.objects[key] = data
}

// All lists the keys.
func (b *Bucket) All() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.objects))
}
