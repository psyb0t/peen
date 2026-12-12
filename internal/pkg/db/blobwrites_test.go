package db

import (
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

const blobWritesTestStep = time.Hour

// blobWritesClock is a clock a test moves by hand.
type blobWritesClock struct {
	mutex sync.Mutex
	now   time.Time
}

func (c *blobWritesClock) Now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.now
}

func (c *blobWritesClock) Advance(duration time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.now = c.now.Add(duration)
}

func openBlobWritesHandle(t *testing.T) (*Handle, *blobWritesClock) {
	t.Helper()

	clock := &blobWritesClock{now: time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)}

	handle, err := Open(t.Context(),
		Config{Directory: t.TempDir(), Clock: clock.Now})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	return handle, clock
}

func blobWritesBlob(label string) contentblob.Blob {
	data := []byte(`"` + label + strings.Repeat(" text", 20) + `"`)

	return contentblob.Blob{Hash: contentblob.Hash(data), Data: data}
}

func TestContentBlobStoreOpenedAtIsWhenTheHandleOpened(t *testing.T) {
	t.Parallel()

	handle, clock := openBlobWritesHandle(t)
	opened := clock.Now()

	clock.Advance(blobWritesTestStep)

	store := handle.ContentBlobs()
	assert.True(t, opened.Equal(store.OpenedAt()))
	assert.True(t, clock.Now().Equal(store.Now()))
	assert.True(t, store.TracksWrites())
}

func TestContentBlobStoreWithoutAHandleTracksNothing(t *testing.T) {
	t.Parallel()

	handle, _ := openBlobWritesHandle(t)
	store := &ContentBlobStore{gormDB: handle.GormDB}
	blob := blobWritesBlob("untracked")

	require.NoError(t, store.PutContentBlobs(t.Context(),
		[]contentblob.Blob{blob}))
	assert.False(t, store.TracksWrites())
	assert.WithinDuration(t, time.Now(), store.OpenedAt(), time.Minute)
	assert.WithinDuration(t, time.Now(), store.Now(), time.Minute)

	deleted, kept, err := store.DeleteContentBlobs(t.Context(),
		[]string{blob.Hash}, time.Now())
	require.NoError(t, err)
	assert.Zero(t, deleted, "without a recent-write set nothing may be deleted")
	assert.Equal(t, 1, kept)
}

// Every create statement on content_blobs is recorded, whichever code issues
// it, and one that finds the blob already stored is recorded again, because
// the row being written starts to name it then.
func TestContentBlobRecordingSeesEveryWriter(t *testing.T) {
	t.Parallel()

	handle, clock := openBlobWritesHandle(t)
	store := handle.ContentBlobs()
	repository := repositories.Use(handle.GormDB).ContentBlob
	blob := blobWritesBlob("direct")
	row := &models.ContentBlob{Hash: blob.Hash, Data: blob.Data}

	require.NoError(t, repository.WithContext(t.Context()).Create(row))

	clock.Advance(blobWritesTestStep)
	before := clock.Now()
	clock.Advance(blobWritesTestStep)

	require.NoError(t, repository.WithContext(t.Context()).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(&models.ContentBlob{Hash: blob.Hash, Data: blob.Data}))

	deleted, kept, err := store.DeleteContentBlobs(t.Context(),
		[]string{blob.Hash}, before)
	require.NoError(t, err)
	assert.Zero(t, deleted, "written again after the cutoff")
	assert.Equal(t, 1, kept)

	deleted, kept, err = store.DeleteContentBlobs(t.Context(),
		[]string{blob.Hash}, clock.Now())
	require.NoError(t, err)
	assert.Equal(t, 1, deleted, "nothing wrote it after the cutoff")
	assert.Zero(t, kept)
}

func TestContentBlobRecordingSeesABatch(t *testing.T) {
	t.Parallel()

	handle, clock := openBlobWritesHandle(t)
	blobs := []contentblob.Blob{blobWritesBlob("one"), blobWritesBlob("two")}
	rows := make([]*models.ContentBlob, 0, len(blobs))

	for _, blob := range blobs {
		rows = append(rows, &models.ContentBlob{Hash: blob.Hash, Data: blob.Data})
	}

	require.NoError(t, repositories.Use(handle.GormDB).ContentBlob.
		WithContext(t.Context()).Create(rows...))

	hashes := []string{blobs[0].Hash, blobs[1].Hash}
	clock.Advance(blobWritesTestStep)

	deleted, kept, err := handle.ContentBlobs().DeleteContentBlobs(
		t.Context(), hashes, clock.Now().Add(-2*blobWritesTestStep))
	require.NoError(t, err)
	assert.Zero(t, deleted)
	assert.Equal(t, 2, kept)
}

func TestListContentBlobHashesPagesInOrder(t *testing.T) {
	t.Parallel()

	handle, _ := openBlobWritesHandle(t)
	store := handle.ContentBlobs()
	blobs := []contentblob.Blob{
		blobWritesBlob("a"), blobWritesBlob("b"), blobWritesBlob("c"),
		blobWritesBlob("d"), blobWritesBlob("e"),
	}

	require.NoError(t, store.PutContentBlobs(t.Context(), blobs))

	var (
		listed []string
		after  string
	)

	for {
		page, err := store.ListContentBlobHashes(t.Context(), after, 2)
		require.NoError(t, err)
		require.LessOrEqual(t, len(page), 2)

		if len(page) == 0 {
			break
		}

		listed = append(listed, page...)
		after = page[len(page)-1]
	}

	assert.Len(t, listed, len(blobs))
	assert.IsIncreasing(t, listed)

	one, err := store.ListContentBlobHashes(t.Context(), "", 0)
	require.NoError(t, err)
	assert.Len(t, one, 1, "a limit below one still returns one hash")
}

func TestVisitContentBlobsReadsEachStoredBlob(t *testing.T) {
	t.Parallel()

	handle, _ := openBlobWritesHandle(t)
	store := handle.ContentBlobs()
	first, second := blobWritesBlob("first"), blobWritesBlob("second")

	require.NoError(t, store.PutContentBlobs(t.Context(),
		[]contentblob.Blob{first, second}))

	seen := map[string]string{}

	err := store.VisitContentBlobs(t.Context(),
		[]string{first.Hash, second.Hash, strings.Repeat("0", 64)},
		func(hash string, data []byte) { seen[hash] = string(data) })
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		first.Hash: string(first.Data), second.Hash: string(second.Data),
	}, seen, "a hash that is not stored is skipped")
}

func TestDeleteContentBlobsRemovesOnlyOldBlobs(t *testing.T) {
	t.Parallel()

	handle, clock := openBlobWritesHandle(t)
	store := handle.ContentBlobs()
	old, fresh := blobWritesBlob("old"), blobWritesBlob("fresh")

	require.NoError(t, store.PutContentBlobs(t.Context(),
		[]contentblob.Blob{old}))
	clock.Advance(blobWritesTestStep)
	require.NoError(t, store.PutContentBlobs(t.Context(),
		[]contentblob.Blob{fresh}))

	cutoff := clock.Now().Add(-blobWritesTestStep / 2)

	deleted, kept, err := store.DeleteContentBlobs(t.Context(),
		[]string{old.Hash, fresh.Hash}, cutoff)
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.Equal(t, 1, kept)

	found, err := store.GetContentBlobs(t.Context(),
		[]string{old.Hash, fresh.Hash})
	require.NoError(t, err)
	assert.Contains(t, found, fresh.Hash)
	assert.NotContains(t, found, old.Hash)

	deleted, kept, err = store.DeleteContentBlobs(t.Context(), nil, cutoff)
	require.NoError(t, err)
	assert.Zero(t, deleted+kept)
}

func TestMaintenanceHandlesReachEachFile(t *testing.T) {
	t.Parallel()

	handle, _ := openBlobWritesHandle(t)
	assert.NotSame(t, handle.SQLDB(), handle.ReadDB(),
		"a file database reads through its own pool")

	memory, err := Open(t.Context(), Config{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, memory.Close()) })
	assert.Same(t, memory.SQLDB(), memory.ReadDB())

	var (
		none      *Handle
		workflows *WorkflowStorage
		metrics   *MetricsStorage
	)

	assert.Nil(t, none.ReadDB())
	assert.Nil(t, workflows.SQLDB())
	assert.Nil(t, workflows.ReadDB())
	assert.Nil(t, metrics.SQLDB())

	opened, err := OpenWorkflowStorage(t.Context(),
		Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	assert.NotNil(t, opened.SQLDB())
	assert.NotSame(t, opened.SQLDB(), opened.ReadDB())

	inMemory, err := OpenWorkflowStorage(t.Context(), Config{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, inMemory.Close()) })
	assert.Same(t, inMemory.SQLDB(), inMemory.ReadDB())

	stored, err := OpenMetricsStorage(t.Context(),
		Config{Directory: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, stored.Close()) })
	assert.NotNil(t, stored.SQLDB())
}

func TestNewDatabaseFilesAreCreatedWithIncrementalAutoVacuum(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	config := Config{Directory: directory}

	handle, err := Open(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	workflows, err := OpenWorkflowStorage(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, workflows.Close()) })

	metrics, err := OpenMetricsStorage(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, metrics.Close()) })

	for name, database := range map[string]*sql.DB{
		"peen.db":      handle.SQLDB(),
		"workflows.db": workflows.SQLDB(),
		"metrics.db":   metrics.SQLDB(),
	} {
		var mode int

		require.NoError(t, database.QueryRowContext(t.Context(),
			"PRAGMA auto_vacuum").Scan(&mode), name)
		assert.Equal(t, sqliteAutoVacuumIncremental, mode, name)
	}
}
