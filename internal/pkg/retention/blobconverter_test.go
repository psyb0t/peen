package retention

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A converter trusts a blob it put for StoredBlobTTL. The sweep deletes an
// unreferenced blob once it is older than the grace. If the TTL were not
// shorter, a converter could skip the put of a blob the sweep already deleted.
func TestConverterTTLIsShorterThanTheBlobSweepGrace(t *testing.T) {
	t.Parallel()

	assert.Less(t, contentblob.StoredBlobTTL, DefaultBlobGrace)
	assert.Positive(t, contentblob.StoredBlobTTL)
}

type convertedDocument struct {
	Label    string            `json:"label"`
	Messages []json.RawMessage `json:"messages"`
}

func convertedValue(t *testing.T) convertedDocument {
	t.Helper()

	var value convertedDocument
	require.NoError(t, json.Unmarshal([]byte(longDocument("converted")),
		&value))

	return value
}

// A payload is written, nothing names its blobs, the sweep deletes them after
// the grace, and the same content is written again: the converter must store
// the blobs again, or the payload would name blobs that no longer exist.
func TestConverterStoresABlobAgainAfterTheSweepDeletedIt(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	f.pastStartup()

	converter := contentblob.NewConverterWithClock(f.handle.ContentBlobs(),
		f.clock.Now)

	first, err := converter.To(convertedValue(t))
	require.NoError(t, err)

	stored := f.blobCount()
	require.Positive(t, stored)

	f.clock.Advance(DefaultBlobGrace + time.Minute)

	result := f.sweep(sweepTestLimit)
	require.Equal(t, stored, result.Deleted, "nothing named the blobs")
	require.Zero(t, f.blobCount())

	second, err := converter.To(convertedValue(t))
	require.NoError(t, err)
	assert.Equal(t, string(first), string(second))
	assert.Equal(t, stored, f.blobCount(), "the blobs are stored again")

	var decoded convertedDocument
	require.NoError(t, contentblob.NewConverterWithClock(
		f.handle.ContentBlobs(), f.clock.Now).From(second, &decoded))
	want, err := json.Marshal(convertedValue(t))
	require.NoError(t, err)

	got, err := json.Marshal(decoded)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))

	// The put just now is inside the grace, so the sweep keeps the blobs
	// until a row names them.
	again := f.sweep(sweepTestLimit)
	assert.Zero(t, again.Deleted)
	assert.Equal(t, stored, f.blobCount())
}

// Between the TTL and the grace there is no moment at which the converter
// trusts a put that the sweep may delete.
func TestConverterNeverTrustsAPutTheSweepMayDelete(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	f.pastStartup()

	converter := contentblob.NewConverterWithClock(f.handle.ContentBlobs(),
		f.clock.Now)

	_, err := converter.To(convertedValue(t))
	require.NoError(t, err)

	stored := f.blobCount()

	// Just inside the TTL the converter skips the put, and the sweep keeps
	// the blobs.
	f.clock.Advance(contentblob.StoredBlobTTL - time.Second)
	assert.Zero(t, f.sweep(sweepTestLimit).Deleted)

	// From the TTL on the converter puts again, which keeps them in the set
	// of recent writes for another grace.
	f.clock.Advance(time.Second)

	_, err = converter.To(convertedValue(t))
	require.NoError(t, err)

	f.clock.Advance(DefaultBlobGrace - time.Second)
	assert.Zero(t, f.sweep(sweepTestLimit).Deleted,
		"the blobs were written again less than a grace ago")
	assert.Equal(t, stored, f.blobCount())
}
