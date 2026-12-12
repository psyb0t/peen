package db

import (
	"context"
	"database/sql"
	"reflect"
	"sync"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/psyb0t/peen/internal/pkg/runtimecontext"
	"gorm.io/gorm"
)

const (
	// blobWriteRetention is how long a written hash stays in the recent set.
	// A sweep protects every hash written since its mark began minus its
	// grace period, so the set has to reach back past both.
	blobWriteRetention = 3 * time.Hour

	// blobWritePruneEvery spaces the passes that drop expired entries.
	blobWritePruneEvery = time.Minute

	contentBlobTable          = "content_blobs"
	contentBlobRecordCallback = "peen:record_content_blobs"
	contentBlobHashField      = "Hash"
	contentBlobListLimit      = 5000
)

// blobWrites remembers every blob hash this process wrote, with the time. A
// writer stores a blob before the row that names it commits, so a sweep that
// looks for unreferenced blobs must skip the ones written lately. All writers
// live in this process, so a restart empties the set, and the sweep refuses
// to run until a grace period has passed since opening.
type blobWrites struct {
	mutex     sync.Mutex
	now       func() time.Time
	openedAt  time.Time
	written   map[string]time.Time
	lastPrune time.Time
}

func newBlobWrites(now func() time.Time) *blobWrites {
	if now == nil {
		now = time.Now
	}

	opened := now()

	return &blobWrites{
		now: now, openedAt: opened, lastPrune: opened,
		written: map[string]time.Time{},
	}
}

func (w *blobWrites) record(hashes []string) {
	if len(hashes) == 0 {
		return
	}

	w.mutex.Lock()
	defer w.mutex.Unlock()

	now := w.now()
	for _, hash := range hashes {
		w.written[hash] = now
	}

	if now.Sub(w.lastPrune) < blobWritePruneEvery {
		return
	}

	w.lastPrune = now

	for hash, at := range w.written {
		if now.Sub(at) > blobWriteRetention {
			delete(w.written, hash)
		}
	}
}

func (w *blobWrites) writtenSince(hash string, since time.Time) bool {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	at, ok := w.written[hash]

	return ok && at.After(since)
}

// installContentBlobRecording registers the callback that records every hash
// a create statement on content_blobs names, whichever code path issues it:
// the blob store, a session transaction, or message images. A blob that
// already exists is recorded too, because the row being written starts to
// reference it now.
func installContentBlobRecording(
	database *gorm.DB,
	writes *blobWrites,
) error {
	err := database.Callback().Create().Before("gorm:create").
		Register(contentBlobRecordCallback, func(tx *gorm.DB) {
			writes.record(createdBlobHashes(tx))
		})
	if err != nil {
		return ctxerrors.Wrap(err, "register content blob recording")
	}

	return nil
}

func createdBlobHashes(tx *gorm.DB) []string {
	statement := tx.Statement
	if statement == nil || statement.Schema == nil ||
		statement.Schema.Table != contentBlobTable {
		return nil
	}

	field := statement.Schema.LookUpField(contentBlobHashField)
	if field == nil {
		return nil
	}

	value := reflect.Indirect(statement.ReflectValue)

	if value.Kind() == reflect.Struct {
		return blobHash(tx, field.ValueOf, value)
	}

	if value.Kind() != reflect.Slice && value.Kind() != reflect.Array {
		return nil
	}

	hashes := make([]string, 0, value.Len())

	for index := range value.Len() {
		hashes = append(hashes, blobHash(tx, field.ValueOf,
			reflect.Indirect(value.Index(index)))...)
	}

	return hashes
}

func blobHash(
	tx *gorm.DB,
	valueOf func(context.Context, reflect.Value) (any, bool),
	row reflect.Value,
) []string {
	if !row.IsValid() || row.Kind() != reflect.Struct {
		return nil
	}

	value, _ := valueOf(tx.Statement.Context, row)

	hash, ok := value.(string)
	if !ok || hash == "" {
		return nil
	}

	return []string{hash}
}

// OpenedAt is when this database handle was opened. Blobs written by an
// earlier process are not in the recent set, so nothing may be swept until a
// grace period has passed since then.
func (s *ContentBlobStore) OpenedAt() time.Time {
	if s.writes == nil {
		return time.Now()
	}

	return s.writes.openedAt
}

// Now is the clock the recent set uses.
func (s *ContentBlobStore) Now() time.Time {
	if s.writes == nil {
		return time.Now()
	}

	return s.writes.now()
}

// TracksWrites reports whether this store records the blobs written through
// its database handle. A sweep needs it.
func (s *ContentBlobStore) TracksWrites() bool {
	return s.writes != nil
}

// ListContentBlobHashes returns up to limit stored hashes greater than after,
// in order. It reads through the reader pool and never loads blob bytes. It
// serves the sweep in this process only; no worker request reaches it.
func (s *ContentBlobStore) ListContentBlobHashes(
	ctx context.Context,
	after string,
	limit int,
) ([]string, error) {
	limit = max(1, min(limit, contentBlobListLimit))
	repository := repositories.Use(s.gormDB).ContentBlob

	rows, err := repository.WithContext(ctx).
		Select(repository.Hash).
		Where(repository.Hash.Gt(after)).
		Order(repository.Hash).
		Limit(limit).
		Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "list content blob hashes")
	}

	hashes := make([]string, 0, len(rows))
	for _, row := range rows {
		hashes = append(hashes, row.Hash)
	}

	return hashes, nil
}

// VisitContentBlobs reads the stored blobs of the given hashes one row at a
// time, so a request that names large blobs holds one of them in memory, and
// calls visit with each. A hash that is not stored is skipped. The data is
// valid only during the call.
func (s *ContentBlobStore) VisitContentBlobs(
	ctx context.Context,
	hashes []string,
	visit func(hash string, data []byte),
) error {
	repository := repositories.Use(s.gormDB).ContentBlob

	rows, err := repository.WithContext(ctx).
		Where(repository.Hash.In(hashes...)).
		Rows()
	if err != nil {
		return ctxerrors.Wrap(err, "read content blobs")
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			runtimecontext.Logger(ctx).Warn("close content blob rows",
				"reason", "content_blob_rows_close_failed", "err", closeErr)
		}
	}()

	for rows.Next() {
		var row models.ContentBlob
		if err := s.gormDB.ScanRows(rows, &row); err != nil {
			return ctxerrors.Wrap(err, "scan content blob")
		}

		visit(row.Hash, row.Data)
	}

	if err := rows.Err(); err != nil {
		return ctxerrors.Wrap(err, "iterate content blobs")
	}

	return nil
}

// DeleteContentBlobs deletes the given blobs, except any written after
// protectedSince. The check runs inside the write transaction, which holds
// the only writer connection, so a write that recorded its hash before the
// check is seen and one that records after it waits until the delete ends.
// It returns how many blobs it deleted and how many it kept as recent.
func (s *ContentBlobStore) DeleteContentBlobs(
	ctx context.Context,
	hashes []string,
	protectedSince time.Time,
) (int, int, error) {
	if s.writes == nil {
		return 0, len(hashes), nil
	}

	var deleted, kept int

	err := repositories.Use(s.gormDB).Transaction(
		func(tx *repositories.Query) error {
			victims := make([]string, 0, len(hashes))

			for _, hash := range hashes {
				if s.writes.writtenSince(hash, protectedSince) {
					kept++

					continue
				}

				victims = append(victims, hash)
			}

			if len(victims) == 0 {
				return nil
			}

			repository := tx.ContentBlob

			result, err := repository.WithContext(ctx).
				Where(repository.Hash.In(victims...)).
				Delete()
			if err != nil {
				return ctxerrors.Wrap(err, "delete content blobs")
			}

			deleted = int(result.RowsAffected)

			return nil
		})
	if err != nil {
		return 0, 0, ctxerrors.Wrap(err, "delete content blobs")
	}

	return deleted, kept, nil
}

// ReadDB returns the reader pool of peen.db, or the single connection when
// the database is in memory. Maintenance reads that need stored text as it is
// written, without the compacted-column expansion, use it.
func (h *Handle) ReadDB() *sql.DB {
	if h == nil {
		return nil
	}

	if h.readDB != nil {
		return h.readDB
	}

	return h.sqlDB
}

// SQLDB returns the writer connection of workflows.db, for maintenance.
func (s *WorkflowStorage) SQLDB() *sql.DB {
	if s == nil {
		return nil
	}

	return s.sqlDB
}

// ReadDB returns the reader pool of workflows.db, or the writer connection
// when the database is in memory.
func (s *WorkflowStorage) ReadDB() *sql.DB {
	if s == nil {
		return nil
	}

	if s.readDB != nil {
		return s.readDB
	}

	return s.sqlDB
}

// SQLDB returns the connection of metrics.db, for maintenance.
func (s *MetricsStorage) SQLDB() *sql.DB {
	if s == nil {
		return nil
	}

	return s.sqlDB
}
