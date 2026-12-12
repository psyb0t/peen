package contentblob

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/go-workflows/backend/converter"
	"github.com/psyb0t/go-workflows/backend/payload"
)

const (
	// DefaultCacheBytes bounds the blob bytes one cache keeps in memory. A
	// workflow replays its whole history on every task, and a store loads the
	// same contexts again and again, so the same blobs are read repeatedly.
	DefaultCacheBytes = 64 << 20

	// converterStoreTimeout bounds one blob put or get. The SDK's converter
	// interface carries no context.
	converterStoreTimeout = time.Minute

	// StoredBlobTTL is how long a converter trusts that a blob it put is
	// still in the store. After it, the next payload with that blob puts it
	// again. A blob garbage collector deletes blobs no row names once they
	// are older than its grace period, so this must stay shorter than that
	// grace: a put that is still trusted then has not yet become deletable.
	StoredBlobTTL = 5 * time.Minute
)

// Store persists blobs. Putting a blob that is already stored is a no-op.
type Store interface {
	PutContentBlobs(ctx context.Context, blobs []Blob) error
	GetContentBlobs(ctx context.Context, hashes []string) (
		map[string][]byte, error)
}

// Converter is a go-workflows payload converter that stores repeated parts
// once. Workflow inputs and results repeat the turn context in every event,
// and a compacted payload holds each repeat as a hash.
type Converter struct {
	store Store
	cache *Cache
	fetch FetchFunc
	now   func() time.Time

	// putAt holds when each blob this converter put was last put, from the
	// start of that put. The read cache says nothing about the store, which
	// may have deleted a blob that nothing names any more.
	mutex sync.Mutex
	putAt map[string]time.Time
}

var _ converter.Converter = (*Converter)(nil)

// NewConverter returns a converter backed by store.
func NewConverter(store Store) *Converter {
	return NewConverterWithClock(store, time.Now)
}

// NewConverterWithClock returns a converter that reads the time from now when
// it decides whether a blob it put is still trusted. A test makes time pass
// with it; the store's own clock should be the same one.
func NewConverterWithClock(store Store, now func() time.Time) *Converter {
	c := &Converter{
		store: store, cache: NewCache(DefaultCacheBytes),
		now: now, putAt: map[string]time.Time{},
	}
	c.fetch = CachedFetch(c.cache, c.load)

	return c
}

// To encodes v as JSON, stores its repeated parts, and returns the compacted
// payload. A blob this converter put less than StoredBlobTTL ago is not put
// again; any other is, even when it was read or put earlier.
func (c *Converter) To(v any) (payload.Payload, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "encode workflow payload")
	}

	compacted, blobs := Compact(encoded)
	startedAt := c.now()

	missing := c.unstored(blobs, startedAt)
	if len(missing) == 0 {
		return compacted, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(),
		converterStoreTimeout)
	defer cancel()

	if err := c.store.PutContentBlobs(ctx, missing); err != nil {
		return nil, ctxerrors.Wrap(err, "store workflow payload blobs")
	}

	c.mutex.Lock()
	for _, blob := range missing {
		c.putAt[blob.Hash] = startedAt
	}
	c.mutex.Unlock()

	for _, blob := range missing {
		c.cache.Add(blob.Hash, blob.Data)
	}

	return compacted, nil
}

// unstored returns the blobs not put within StoredBlobTTL before now, and
// forgets the puts older than that.
func (c *Converter) unstored(blobs []Blob, now time.Time) []Blob {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	for hash, putAt := range c.putAt {
		if now.Sub(putAt) >= StoredBlobTTL {
			delete(c.putAt, hash)
		}
	}

	missing := make([]Blob, 0, len(blobs))

	for _, blob := range blobs {
		if _, put := c.putAt[blob.Hash]; !put {
			missing = append(missing, blob)
		}
	}

	return missing
}

// From restores a payload To wrote, or a plain JSON payload, into vptr.
func (c *Converter) From(data payload.Payload, vptr any) error {
	expanded, err := Expand(data, c.fetch)
	if err != nil {
		return ctxerrors.Wrap(err, "expand workflow payload")
	}

	if err := json.Unmarshal(expanded, vptr); err != nil {
		return ctxerrors.Wrap(err, "decode workflow payload")
	}

	return nil
}

func (c *Converter) load(hashes []string) (map[string][]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(),
		converterStoreTimeout)
	defer cancel()

	stored, err := c.store.GetContentBlobs(ctx, hashes)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "read workflow payload blobs")
	}

	return stored, nil
}
