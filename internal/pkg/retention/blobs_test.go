package retention

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/go-workflows/backend/history"
	"github.com/psyb0t/go-workflows/backend/payload"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sweepTestLimit       = 1000
	sweepTestPastGrace   = time.Hour
	sweepTestInsideGrace = 5 * time.Minute
	sweepTestImageBytes  = 2048
	nestedElements       = 300
)

func sweepDepsOf(f *blobFixture) SweepDeps {
	return SweepDeps{Database: f.handle, Workflows: f.workflows}
}

// plainBlob is a blob nothing refers to unless a test makes a row do so.
func plainBlob(label string) contentblob.Blob {
	data := []byte(`"` + label + strings.Repeat(" blob text", 60) + `"`)

	return contentblob.Blob{Hash: contentblob.Hash(data), Data: data}
}

// compactedDocument returns a document in the current form and its blobs.
func compactedDocument(t *testing.T, label string) (string, []contentblob.Blob) {
	t.Helper()

	compacted, blobs := contentblob.Compact([]byte(longDocument(label)))
	require.NotEmpty(t, blobs)

	return string(compacted), blobs
}

// pastStartup moves the clock beyond the startup grace period.
func (f *blobFixture) pastStartup() {
	f.clock.Advance(sweepTestPastGrace)
}

// addWorkflowPayload stores a payload in workflows.db the way go-workflows
// does: inside the JSON of an event's attributes, as a base64 byte slice.
func (f *blobFixture) addWorkflowPayload(compacted string) {
	f.t.Helper()

	attributes, err := history.SerializeAttributes(
		&history.ExecutionStartedAttributes{
			Name:   "fixtureWorkflow",
			Inputs: []payload.Payload{payload.Payload(compacted)},
		})
	require.NoError(f.t, err)

	_, err = f.workflows.SQLDB().ExecContext(f.t.Context(),
		`INSERT INTO attributes (id, instance_id, execution_id, data)
		VALUES (?, ?, ?, ?)`,
		uuid.NewString(), uuid.NewString(), uuid.NewString(), attributes)
	require.NoError(f.t, err)
}

func (f *blobFixture) sweep(limit int) SweepResult {
	f.t.Helper()

	result, err := SweepBlobs(f.t.Context(), sweepDepsOf(f), limit)
	require.NoError(f.t, err)

	return result
}

func TestSweepDeletesAnUnreferencedBlobAndKeepsReferencedOnes(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	compacted, blobs := compactedDocument(t, "referenced")
	f.putBlobs(blobs)
	f.setExecutionContext(f.endedExecution, compacted)

	orphan := plainBlob("orphan")
	f.putBlobs([]contentblob.Blob{orphan})
	f.pastStartup()

	result := f.sweep(sweepTestLimit)

	assert.Equal(t, 1, result.Deleted)
	assert.Equal(t, len(blobs)+1, result.Scanned)
	assert.False(t, result.More)
	assert.False(t, f.hasBlob(orphan.Hash))

	for _, blob := range blobs {
		assert.True(t, f.hasBlob(blob.Hash), "referenced blob kept")
	}

	execution, err := f.store.GetExecution(t.Context(), f.sessionID,
		f.endedExecution)
	require.NoError(t, err)
	assert.Equal(t, longDocument("referenced"), execution.ContextJSON)
}

func TestSweepWaitsForTheGracePeriodAfterStartup(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	orphan := plainBlob("orphan")
	f.putBlobs([]contentblob.Blob{orphan})

	_, err := SweepBlobs(t.Context(), sweepDepsOf(f), sweepTestLimit)
	require.ErrorIs(t, err, ErrSweepNotReady)
	require.ErrorIs(t, err, commerr.ErrInvalidState)
	assert.True(t, f.hasBlob(orphan.Hash))

	f.clock.Advance(DefaultBlobGrace + time.Minute)

	result := f.sweep(sweepTestLimit)
	assert.Equal(t, 1, result.Deleted)
}

func TestSweepKeepsABlobWrittenInsideTheGracePeriod(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	f.pastStartup()

	// Stored, but the row that will name it has not committed yet.
	fresh := plainBlob("fresh")
	f.putBlobs([]contentblob.Blob{fresh})
	f.clock.Advance(sweepTestInsideGrace)

	result := f.sweep(sweepTestLimit)
	assert.Zero(t, result.Deleted)
	assert.Equal(t, 1, result.Protected)
	assert.True(t, f.hasBlob(fresh.Hash))

	f.clock.Advance(DefaultBlobGrace)

	result = f.sweep(sweepTestLimit)
	assert.Equal(t, 1, result.Deleted)
	assert.False(t, f.hasBlob(fresh.Hash))
}

// The session store and message images write content_blobs through their own
// transactions, not through the blob store. They are protected as well.
func TestSweepKeepsABlobAnyWriterJustStored(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	f.pastStartup()

	direct := plainBlob("direct")
	require.NoError(t, f.query.ContentBlob.WithContext(t.Context()).
		Create(&models.ContentBlob{Hash: direct.Hash, Data: direct.Data}))
	f.clock.Advance(sweepTestInsideGrace)

	result := f.sweep(sweepTestLimit)
	assert.Zero(t, result.Deleted)
	assert.Equal(t, 1, result.Protected)
	assert.True(t, f.hasBlob(direct.Hash))
}

func TestSweepKeepsABlobOnlyAWorkflowPayloadNames(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	compacted, blobs := compactedDocument(t, "workflowOnly")
	f.putBlobs(blobs)
	f.addWorkflowPayload(compacted)

	orphan := plainBlob("orphan")
	f.putBlobs([]contentblob.Blob{orphan})
	f.pastStartup()

	result := f.sweep(sweepTestLimit)

	assert.Equal(t, 1, result.Deleted)
	assert.False(t, f.hasBlob(orphan.Hash))

	for _, blob := range blobs {
		assert.True(t, f.hasBlob(blob.Hash), "the payload still needs it")
	}
}

func TestSweepFollowsReferencesFromBlobToBlob(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	compacted, blobs := nestedDocument(t)

	roots := contentblob.References([]byte(compacted))
	require.Less(t, len(roots), len(blobs),
		"some blobs are named only by other blobs")

	f.putBlobs(blobs)
	f.setExecutionContext(f.endedExecution, compacted)

	orphan := plainBlob("orphan")
	f.putBlobs([]contentblob.Blob{orphan})
	f.pastStartup()

	result := f.sweep(sweepTestLimit)

	assert.Equal(t, 1, result.Deleted)

	for _, blob := range blobs {
		assert.True(t, f.hasBlob(blob.Hash))
	}
}

// nestedDocument is a document whose compacted form names one blob, which
// names runs of elements, which name more.
func nestedDocument(t *testing.T) (string, []contentblob.Blob) {
	t.Helper()

	elements := make([]string, 0, nestedElements)
	for index := range nestedElements {
		elements = append(elements, fmt.Sprintf(
			`{"role":"user","content":"message %03d, one of many elements"}`,
			index))
	}

	compacted, blobs := contentblob.Compact(
		[]byte(`{"messages":[` + strings.Join(elements, ",") + `]}`))
	require.NotEmpty(t, blobs)

	return string(compacted), blobs
}

func TestSweepKeepsImagesAMessageOrAContextNames(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	f.endTurn(t.Context(), f.runningTurn)
	f.store.ReleaseTurn(f.runningLease)

	attached := []byte(strings.Repeat("attached image bytes ", sweepTestImageBytes))

	_, err := f.store.AcquireTurn(t.Context(), f.sessionID,
		session.StartTurnInput{
			RequestID: uuid.New(), Workspace: fixtureWorkspace,
			Messages: []session.MessageInput{{
				Role: models.MessageRoleUser, Content: "look at this",
				Images: []session.MessageImage{{
					MediaType: "image/png", Data: attached,
				}},
			}},
		})
	require.NoError(t, err)

	// An image only a saved context names, as the agent saves one.
	inContext := session.ImageBlob([]byte("context image bytes"))
	contextBlob := contentblob.Blob{
		Hash: contentblob.Hash(inContext), Data: inContext,
	}
	f.putBlobs([]contentblob.Blob{contextBlob})
	f.setExecutionContext(f.endedExecution, `{"messages":[{"image":{"url":`+
		`"peen-blob:`+contextBlob.Hash+`"}}]}`)

	orphanImage := session.ImageBlob([]byte("nobody uses this image"))
	orphan := contentblob.Blob{
		Hash: contentblob.Hash(orphanImage), Data: orphanImage,
	}
	f.putBlobs([]contentblob.Blob{orphan})
	f.pastStartup()

	result := f.sweep(sweepTestLimit)

	assert.Equal(t, 1, result.Deleted)
	assert.False(t, f.hasBlob(orphan.Hash))
	assert.True(t, f.hasBlob(contextBlob.Hash))
	assert.True(t, f.hasBlob(session.ImageBlobHash(attached)))
}

func TestSweepDeletesNothingWhenItCannotFinishMarking(t *testing.T) {
	t.Parallel()

	t.Run("workflow storage is unreadable", func(t *testing.T) {
		t.Parallel()

		f := newBlobFixture(t)
		orphan := plainBlob("orphan")
		f.putBlobs([]contentblob.Blob{orphan})
		f.pastStartup()
		require.NoError(t, f.workflows.Close())

		result, err := SweepBlobs(t.Context(), sweepDepsOf(f), sweepTestLimit)
		require.Error(t, err)
		assert.Zero(t, result.Deleted)
		assert.True(t, f.hasBlob(orphan.Hash))
	})

	t.Run("context cancelled", func(t *testing.T) {
		t.Parallel()

		f := newBlobFixture(t)
		orphan := plainBlob("orphan")
		f.putBlobs([]contentblob.Blob{orphan})
		f.pastStartup()

		cancelled, cancel := context.WithCancel(t.Context())
		cancel()

		result, err := SweepBlobs(cancelled, sweepDepsOf(f), sweepTestLimit)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, result.Deleted)
		assert.True(t, f.hasBlob(orphan.Hash))
	})
}

func TestSweepStopsWhenItsMarkGetsTooOld(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	orphan := plainBlob("orphan")
	f.putBlobs([]contentblob.Blob{orphan})
	f.pastStartup()

	// Every clock reading from now on is two hours after the last.
	f.clock.SetStep(2 * maxSweepAge)

	result, err := SweepBlobs(t.Context(), sweepDepsOf(f), sweepTestLimit)
	require.NoError(t, err)
	assert.True(t, result.Expired)
	assert.Zero(t, result.Deleted)
	assert.True(t, f.hasBlob(orphan.Hash))
}

func TestSweepLimitBoundsDeletionsAndResumes(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)
	orphans := []contentblob.Blob{
		plainBlob("one"), plainBlob("two"), plainBlob("three"),
	}
	f.putBlobs(orphans)
	f.pastStartup()

	first := f.sweep(2)
	assert.Equal(t, 2, first.Deleted)
	assert.True(t, first.More)
	assert.Equal(t, 1, f.blobCount())

	second := f.sweep(2)
	assert.Equal(t, 1, second.Deleted)
	assert.False(t, second.More)
	assert.Zero(t, f.blobCount())
}

// The point of recompaction: the old document's blobs are no longer named by
// anything, the sweep takes them, and every row still reads back whole.
func TestSweepAfterRecompactionDeletesOldBlobsAndRowsStillExpand(
	t *testing.T,
) {
	t.Parallel()

	f := newBlobFixture(t)
	old := loadOldDocument(t)
	rows := seedOldRows(f, old, f.endedExecution, f.endedTurn)

	recompacted, err := Recompact(t.Context(), recompactDeps(f),
		recompactTestLimit)
	require.NoError(t, err)
	require.Equal(t, 7, recompacted.Rewritten)

	_, newBlobs := contentblob.Compact([]byte(old.original))
	current := map[string]struct{}{}

	for _, blob := range newBlobs {
		current[blob.Hash] = struct{}{}
	}

	oldOnly := 0

	for _, blob := range old.blobs {
		if _, ok := current[blob.Hash]; !ok {
			oldOnly++
		}
	}

	require.Positive(t, oldOnly)
	f.pastStartup()

	result := f.sweep(sweepTestLimit)
	assert.Equal(t, oldOnly, result.Deleted)
	assert.Equal(t, len(newBlobs), f.blobCount())

	for column, text := range f.readBack(rows) {
		assert.Equal(t, old.original, text, column)
	}

	again := f.sweep(sweepTestLimit)
	assert.Zero(t, again.Deleted)
}

func TestSweepRefusesBadArguments(t *testing.T) {
	t.Parallel()

	f := newBlobFixture(t)

	_, err := SweepBlobs(t.Context(), SweepDeps{Workflows: f.workflows}, 1)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	_, err = SweepBlobs(t.Context(), SweepDeps{Database: f.handle}, 1)
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet,
		"a sweep that cannot read workflow payloads would delete their blobs")

	_, err = SweepBlobs(t.Context(), sweepDepsOf(f), 0)
	require.ErrorIs(t, err, commerr.ErrInvalidArgument)
}

func TestFindHashesTakesOnlyRunsOfExactlySixtyFourHexDigits(t *testing.T) {
	t.Parallel()

	hash := strings.Repeat("ab12", 16)
	upper := strings.ToUpper(hash)

	cases := map[string]struct {
		text string
		want []string
	}{
		"quoted":       {`"` + hash + `"`, []string{hash}},
		"image form":   {`{"url":"peen-blob:` + hash + `"}`, []string{hash}},
		"upper case":   {upper, []string{hash}},
		"at the end":   {"x " + hash, []string{hash}},
		"two":          {hash + "," + hash[1:] + "0", []string{hash, hash[1:] + "0"}},
		"too short":    {hash[1:], nil},
		"too long":     {hash + "0", nil},
		"no hash":      {"just some text", nil},
		"empty":        {"", nil},
		"not all hex":  {hash[:63] + "g", nil},
		"after a word": {"sha256=" + hash, []string{hash}},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got []string

			findHashes([]byte(test.text), func(found string) {
				got = append(got, found)
			})
			assert.Equal(t, test.want, got)
		})
	}
}
