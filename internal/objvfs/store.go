package objvfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

var ErrNotFound = errors.New("object not found")

type ObjectStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, data []byte) error
	Delete(ctx context.Context, key string) error
}

type StreamStore interface {
	ObjectStore
	PutStream(ctx context.Context, key string, r io.ReadSeeker, contentLength int64, sha256Hex, contentType string) error
	GetStream(ctx context.Context, key string) (io.ReadCloser, int64, error)
}

type Presigner interface {
	PresignURL(method, key string, ttl time.Duration) (string, error)
}

type CacheObjectStore interface {
	Head(ctx context.Context, key string) (bool, error)
	Delete(ctx context.Context, key string) error
	PresignURL(method, key string, ttl time.Duration) (string, error)
}

type MemStore struct {
	mu      sync.RWMutex
	objects map[string][]byte
	Gets    int64
	Puts    int64
}

func NewMemStore() *MemStore {
	return &MemStore{objects: make(map[string][]byte)}
}

func (m *MemStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	m.Gets++
	raw, ok := m.objects[key]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp, nil
}

func (m *MemStore) Put(_ context.Context, key string, data []byte) error {
	cp := make([]byte, len(data))
	copy(cp, data)
	m.mu.Lock()
	m.Puts++
	m.objects[key] = cp
	m.mu.Unlock()
	return nil
}

func (m *MemStore) PutStream(_ context.Context, key string, r io.ReadSeeker, _ int64, _, _ string) error {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return m.Put(context.Background(), key, data)
}

func (m *MemStore) GetStream(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	data, err := m.Get(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}

func (m *MemStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.objects, key)
	m.mu.Unlock()
	return nil
}

func (m *MemStore) ObjectCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.objects)
}
