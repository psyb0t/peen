package contentblob

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testClock is the time a converter believes it is.
type testClock struct {
	mutex sync.Mutex
	now   time.Time
}

func (c *testClock) Now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.now
}

func (c *testClock) Advance(duration time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.now = c.now.Add(duration)
}

func newClockedConverter(store Store) (*Converter, *testClock) {
	clock := &testClock{now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}

	return NewConverterWithClock(store, clock.Now), clock
}

func (s *memoryStore) delete() {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.blobs = map[string][]byte{}
}

func (s *memoryStore) stored() int {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return len(s.blobs)
}

func (s *memoryStore) putCount() int {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return s.puts
}

func (s *memoryStore) failPuts(err error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.putErr = err
}

func ttlTestValue() testConversation {
	return testConversation{
		SystemPrompt: longText("system"),
		Messages:     []testMessage{{Role: "user", Content: longText("ask")}},
	}
}

// A blob garbage collector may delete a blob nothing names once it is old
// enough. A converter that still trusted its own old put would then write a
// payload naming a blob that is gone.
func TestConverterPutsABlobAgainAfterTheStoredBlobTTL(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	_, err := converter.To(ttlTestValue())
	require.NoError(t, err)
	require.Equal(t, 1, store.putCount())
	require.Positive(t, store.stored())

	store.delete()
	clock.Advance(StoredBlobTTL)

	encoded, err := converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Equal(t, 2, store.putCount())
	assert.Positive(t, store.stored(), "the deleted blobs are stored again")

	var decoded testConversation
	require.NoError(t, NewConverter(store).From(encoded, &decoded))
	assert.Equal(t, ttlTestValue(), decoded)
}

func TestConverterSkipsAPutInsideTheStoredBlobTTL(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	_, err := converter.To(ttlTestValue())
	require.NoError(t, err)

	clock.Advance(StoredBlobTTL - time.Nanosecond)

	_, err = converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Equal(t, 1, store.putCount(), "a recent put is trusted")
}

// The TTL runs from the last put, not from the first: a payload that keeps
// being written keeps its blob fresh, and one that stops lets it age.
func TestConverterCountsTheTTLFromTheLastPut(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	_, err := converter.To(ttlTestValue())
	require.NoError(t, err)

	clock.Advance(StoredBlobTTL)

	_, err = converter.To(ttlTestValue())
	require.NoError(t, err)
	require.Equal(t, 2, store.putCount())

	clock.Advance(StoredBlobTTL - time.Second)

	_, err = converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Equal(t, 2, store.putCount(),
		"the second put restarted the clock")
}

// Reading a blob says nothing about whether the store still has it later. A
// converter that only read a blob must put it when it writes it.
func TestConverterPutsABlobItOnlyRead(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	writer, _ := newClockedConverter(store)

	encoded, err := writer.To(ttlTestValue())
	require.NoError(t, err)

	reader, _ := newClockedConverter(store)

	var decoded testConversation
	require.NoError(t, reader.From(encoded, &decoded))
	require.Equal(t, 1, store.putCount())

	store.delete()

	_, err = reader.To(ttlTestValue())
	require.NoError(t, err)
	assert.Equal(t, 2, store.putCount())
	assert.Positive(t, store.stored())
}

// Reads may still be served from the cache: a payload that names a blob can
// be read while the blob is cached.
func TestConverterStillReadsFromItsCacheAfterTheTTL(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	encoded, err := converter.To(ttlTestValue())
	require.NoError(t, err)

	clock.Advance(2 * StoredBlobTTL)
	store.delete()

	var decoded testConversation
	require.NoError(t, converter.From(encoded, &decoded))
	assert.Equal(t, ttlTestValue(), decoded)
}

func TestConverterDoesNotTrustABlobWhosePutFailed(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, _ := newClockedConverter(store)

	store.failPuts(errStoreOffline)

	_, err := converter.To(ttlTestValue())
	require.ErrorIs(t, err, errStoreOffline)
	require.Zero(t, store.stored())

	store.failPuts(nil)

	_, err = converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Positive(t, store.stored(), "the failed put was not remembered")
}

func TestConverterKeepsTheOldPutWhenARePutFails(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	_, err := converter.To(ttlTestValue())
	require.NoError(t, err)

	clock.Advance(StoredBlobTTL)
	store.failPuts(errStoreOffline)

	_, err = converter.To(ttlTestValue())
	require.ErrorIs(t, err, errStoreOffline)

	store.failPuts(nil)

	_, err = converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Equal(t, 2, store.putCount(),
		"the failed re-put did not count as a put")
}

func TestConverterIsSafeForConcurrentUseAcrossTheTTL(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	converter, clock := newClockedConverter(store)

	var group sync.WaitGroup

	for worker := range 8 {
		group.Go(func() {
			for round := range 50 {
				if worker == 0 && round%10 == 0 {
					clock.Advance(StoredBlobTTL)
					store.delete()
				}

				encoded, err := converter.To(ttlTestValue())
				assert.NoError(t, err)

				var decoded testConversation
				assert.NoError(t, converter.From(encoded, &decoded))
			}
		})
	}

	group.Wait()

	_, err := converter.To(ttlTestValue())
	require.NoError(t, err)
	assert.Positive(t, store.stored())
}
