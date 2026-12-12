package retention

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"maps"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/db"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"gorm.io/gorm/clause"
)

const (
	// recompactBatchRows is how many rows one write transaction rewrites.
	// Old rows are tens to hundreds of kilobytes, so a batch stays in the
	// low megabytes and the writer is held for a few milliseconds.
	recompactBatchRows = 20

	// recompactBlobBatch keeps one blob insert under SQLite's bound variable
	// limit.
	recompactBlobBatch = 500

	// recompactFetchChunk is how many blobs one read names.
	recompactFetchChunk = 1000

	// recompactCacheBytes bounds the blobs one call keeps while it expands
	// the rows it reads.
	recompactCacheBytes = 32 << 20

	// Rows of an execution in one of these states are rewritten. The terminal
	// states are final: nothing writes those rows again. A paused execution
	// can be resumed, which writes new rows and may complete or fail a step it
	// had started, so a rewrite of its rows is safe only because it keeps the
	// bytes a reader gets and swaps a column only while it holds the text that
	// was read, in a transaction that checks the state again. A running,
	// queued, or reconciling execution is never touched. This list must match
	// recompactableStates.
	recompactableExecutionStates = `('completed', 'failed', 'cancelled', ` +
		`'paused')`
)

// recompactableStates is recompactableExecutionStates for the check that
// runs inside the write transaction.
func recompactableStates() []string {
	return []string{
		string(models.ExecutionStateCompleted),
		string(models.ExecutionStateFailed),
		string(models.ExecutionStateCancelled),
		string(models.ExecutionStatePaused),
	}
}

// Each query lists the rows of one compacted column whose stored text is at
// least contentblob.MinBlobBytes long, after a cursor, in primary key order.
// The compactor moves every value of that size out of a document, so a stored
// document that long was written by an older build or never compacted. Only
// rows no running work writes qualify: executions that ended or are paused,
// their activities and events, and model runs and calls whose turn has ended.
// The third column is the execution the write transaction checks again, empty
// for rows that are not scoped to an execution.
// octet_length reads the length from the record header, not the text.
const (
	queryExecutionContext = `
SELECT id, context_json, id FROM executions
WHERE id > ? AND state IN ` + recompactableExecutionStates + `
  AND octet_length(context_json) >= ?
ORDER BY id LIMIT ?`

	queryActivityInput = `
SELECT a.id, a.input_json, a.execution_id FROM execution_activities AS a
JOIN executions AS e ON e.id = a.execution_id
WHERE a.id > ? AND e.state IN ` + recompactableExecutionStates + `
  AND octet_length(a.input_json) >= ?
ORDER BY a.id LIMIT ?`

	queryActivityOutput = `
SELECT a.id, a.output_json, a.execution_id FROM execution_activities AS a
JOIN executions AS e ON e.id = a.execution_id
WHERE a.id > ? AND e.state IN ` + recompactableExecutionStates + `
  AND a.output_json IS NOT NULL AND octet_length(a.output_json) >= ?
ORDER BY a.id LIMIT ?`

	queryActivityContext = `
SELECT a.id, a.context_json, a.execution_id FROM execution_activities AS a
JOIN executions AS e ON e.id = a.execution_id
WHERE a.id > ? AND e.state IN ` + recompactableExecutionStates + `
  AND octet_length(a.context_json) >= ?
ORDER BY a.id LIMIT ?`

	queryExecutionEventPayload = `
SELECT v.id, v.payload_json, v.execution_id FROM execution_events AS v
JOIN executions AS e ON e.id = v.execution_id
WHERE v.id > ? AND e.state IN ` + recompactableExecutionStates + `
  AND octet_length(v.payload_json) >= ?
ORDER BY v.id LIMIT ?`

	queryModelRunResponse = `
SELECT r.id, r.response_messages_json, '' FROM model_runs AS r
JOIN turns AS t ON t.id = r.turn_id
WHERE r.id > ? AND r.state <> 'running' AND t.state <> 'running'
  AND octet_length(r.response_messages_json) >= ?
ORDER BY r.id LIMIT ?`

	queryModelCallRequest = `
SELECT c.id, c.request_messages_json, '' FROM model_calls AS c
JOIN model_runs AS r ON r.id = c.model_run_id
JOIN turns AS t ON t.id = r.turn_id
WHERE c.id > ? AND c.state <> 'running' AND r.state <> 'running'
  AND t.state <> 'running'
  AND octet_length(c.request_messages_json) >= ?
ORDER BY c.id LIMIT ?`
)

// updateFunc replaces one column of one row with compacted, only while the
// column still holds exactly stored. A row that changed since it was read, or
// is gone, is left alone and reports zero rows.
type updateFunc func(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error)

type recompactColumn struct {
	name   string
	query  string
	update updateFunc
}

// RecompactDeps is what Recompact needs.
type RecompactDeps struct {
	// Database is the open peen.db handle.
	Database *db.Handle
	// State keeps each column's cursor between calls. A nil State makes every
	// call start from the first row of every column.
	State *RecompactState
}

// RecompactState is the in-memory progress of recompaction. A column whose
// cursor reached the end is done until the process restarts, so a pass over
// a database that holds nothing to rewrite reads nothing. A restart begins
// again at the first row, which is how rows an older build wrote after the
// column finished, or rows that were not final then, are found.
type RecompactState struct {
	mutex   sync.Mutex
	cursors map[string]string
	done    map[string]bool
}

// NewRecompactState returns an empty state.
func NewRecompactState() *RecompactState {
	return &RecompactState{
		cursors: map[string]string{},
		done:    map[string]bool{},
	}
}

// RecompactResult counts one Recompact call.
type RecompactResult struct {
	// Examined is the number of candidate rows read.
	Examined int
	// Rewritten is the number of columns replaced by a shorter document.
	Rewritten int
	// Skipped is the number of candidates left as they were: no shorter
	// form, a blob the stored form names is missing, the round trip did not
	// reproduce the bytes, or the row changed after it was read.
	Skipped int
	// SavedBytes is the stored text the rewrites removed.
	SavedBytes int64
	// More is true when a column reached its limit and may hold further
	// candidates, so another call has work.
	More bool
}

// Recompact rewrites, in bounded batches, the rows of every compacted column
// that an older build wrote or that were never compacted into the form the
// current compactor writes. Expanding the new text gives the old text byte
// for byte, which Recompact checks before it writes a row.
//
// limit bounds the candidate rows read from each column in one call. Each
// batch of rows is one short write transaction. A cancelled context ends the
// call between batches and returns the work done so far with the context's
// error.
func Recompact(
	ctx context.Context,
	deps RecompactDeps,
	limit int,
) (RecompactResult, error) {
	if deps.Database == nil || deps.Database.GormDB == nil {
		return RecompactResult{}, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "recompaction database handle")
	}

	if limit <= 0 {
		return RecompactResult{}, ctxerrors.Wrap(
			commerr.ErrInvalidArgument, "recompaction limit must be positive")
	}

	state := deps.State
	if state == nil {
		state = NewRecompactState()
	}

	state.mutex.Lock()
	defer state.mutex.Unlock()

	worker := &recompactor{
		database: deps.Database,
		state:    state,
		cache:    contentblob.NewCache(recompactCacheBytes),
	}

	var result RecompactResult

	for _, column := range recompactColumns() {
		if state.done[column.name] {
			continue
		}

		if err := worker.column(ctx, column, limit, &result); err != nil {
			return result, err
		}
	}

	return result, nil
}

type recompactor struct {
	database *db.Handle
	state    *RecompactState
	cache    *contentblob.Cache
}

type candidate struct {
	id     string
	stored string
	// execution is the owning execution, empty for a row not scoped to one.
	execution string
}

// column reads and rewrites one column's candidates until its limit, its end,
// or a cancelled context.
func (r *recompactor) column(
	ctx context.Context,
	column recompactColumn,
	limit int,
	result *RecompactResult,
) error {
	for remaining := limit; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "recompaction stopped")
		}

		asked := min(remaining, recompactBatchRows)

		rows, err := r.read(ctx, column, asked)
		if err != nil {
			return err
		}

		result.Examined += len(rows)
		remaining -= len(rows)

		if len(rows) > 0 {
			r.state.cursors[column.name] = rows[len(rows)-1].id
		}

		if err := r.rewrite(ctx, column, rows, result); err != nil {
			return err
		}

		// A short batch is the end of the column.
		if len(rows) < asked {
			r.state.done[column.name] = true

			return nil
		}
	}

	result.More = true

	return nil
}

func (r *recompactor) read(
	ctx context.Context,
	column recompactColumn,
	count int,
) ([]candidate, error) {
	rows, err := r.database.ReadDB().QueryContext(ctx, column.query,
		r.state.cursors[column.name], contentblob.MinBlobBytes, count)
	if err != nil {
		return nil, ctxerrors.Wrapf(err, "read %s candidates", column.name)
	}

	defer closeRows(ctx, rows)

	found := make([]candidate, 0, count)

	for rows.Next() {
		var row candidate
		if err := rows.Scan(&row.id, &row.stored, &row.execution); err != nil {
			return nil, ctxerrors.Wrapf(err, "scan %s candidate", column.name)
		}

		found = append(found, row)
	}

	if err := rows.Err(); err != nil {
		return nil, ctxerrors.Wrapf(err, "iterate %s candidates", column.name)
	}

	return found, nil
}

func closeRows(ctx context.Context, rows *sql.Rows) {
	if err := rows.Close(); err != nil {
		ctxscope.GetLogger(ctx).Warn("close recompaction rows",
			"reason", "recompaction_rows_close_failed", "err", err)
	}
}

type pendingRewrite struct {
	id uuid.UUID
	// execution is the execution whose state the write checks again. It is
	// the nil UUID for a row that is not scoped to an execution.
	execution  uuid.UUID
	stored     string
	compacted  string
	blobs      []contentblob.Blob
	savedBytes int64
}

// rewrite prepares every candidate outside the write transaction, then
// writes the ones that shrink in one transaction.
func (r *recompactor) rewrite(
	ctx context.Context,
	column recompactColumn,
	rows []candidate,
	result *RecompactResult,
) error {
	ready := make([]pendingRewrite, 0, len(rows))

	for _, row := range rows {
		prepared, ok := r.prepare(ctx, column, row)
		if !ok {
			result.Skipped++

			continue
		}

		ready = append(ready, prepared)
	}

	if len(ready) == 0 {
		return nil
	}

	changed, err := r.write(ctx, column, ready)
	if err != nil {
		return err
	}

	for _, item := range ready {
		if changed[item.id] {
			result.Rewritten++
			result.SavedBytes += item.savedBytes
		} else {
			result.Skipped++
		}
	}

	return nil
}

// prepare compacts one row's expanded document with the current compactor.
// It reports false for a row that should stay as it is, and logs why when the
// row looks damaged.
func (r *recompactor) prepare(
	ctx context.Context,
	column recompactColumn,
	row candidate,
) (pendingRewrite, bool) {
	id, err := uuid.Parse(row.id)
	if err != nil {
		r.warn(ctx, column, row, "recompaction_id_invalid", err)

		return pendingRewrite{}, false
	}

	original, err := contentblob.Expand([]byte(row.stored), r.fetch(ctx))
	if err != nil {
		r.warn(ctx, column, row, "recompaction_expand_failed", err)

		return pendingRewrite{}, false
	}

	var execution uuid.UUID

	if row.execution != "" {
		execution, err = uuid.Parse(row.execution)
		if err != nil {
			r.warn(ctx, column, row, "recompaction_execution_id_invalid", err)

			return pendingRewrite{}, false
		}
	}

	compacted, blobs := contentblob.Compact(original)
	if len(compacted) >= len(row.stored) {
		return pendingRewrite{}, false
	}

	// The new form must give the old document back exactly.
	restored, err := contentblob.Expand(compacted, memoryFetch(blobs))
	if err != nil || !bytes.Equal(restored, original) {
		r.warn(ctx, column, row, "recompaction_round_trip_failed", err)

		return pendingRewrite{}, false
	}

	return pendingRewrite{
		id: id, execution: execution, stored: row.stored,
		compacted:  string(compacted),
		blobs:      blobs,
		savedBytes: int64(len(row.stored) - len(compacted)),
	}, true
}

func (r *recompactor) warn(
	ctx context.Context,
	column recompactColumn,
	row candidate,
	reason string,
	err error,
) {
	ctxscope.GetLogger(ctx).Warn("recompaction leaves a row as it is",
		"reason", reason, "column", column.name, "row_id", row.id,
		"err", err)
}

func memoryFetch(blobs []contentblob.Blob) contentblob.FetchFunc {
	found := make(map[string][]byte, len(blobs))
	for _, blob := range blobs {
		found[blob.Hash] = blob.Data
	}

	return func(hashes []string) (map[string][]byte, error) {
		stored := make(map[string][]byte, len(hashes))

		for _, hash := range hashes {
			if data, ok := found[hash]; ok {
				stored[hash] = data
			}
		}

		return stored, nil
	}
}

// fetch reads blobs through the reader pool, checking each one once.
func (r *recompactor) fetch(ctx context.Context) contentblob.FetchFunc {
	store := r.database.ContentBlobs()

	return contentblob.CachedFetch(r.cache,
		func(hashes []string) (map[string][]byte, error) {
			found := make(map[string][]byte, len(hashes))

			for chunk := range slices.Chunk(hashes, recompactFetchChunk) {
				part, err := store.GetContentBlobs(ctx, chunk)
				if err != nil {
					return nil, ctxerrors.Wrap(err, "read stored blobs")
				}

				maps.Copy(found, part)
			}

			return found, nil
		})
}

// write stores the new blobs and swaps the columns in one transaction. The
// transaction first checks again that each row's execution is still in a
// state Recompact may rewrite, so an execution that was resumed after its
// rows were read is not touched. The swap names the old text in its where
// clause, so a row a running writer changed since it was read is not
// overwritten, and the blobs it needed stay behind unreferenced, for the
// sweep. The writer connection is single, so no write lands between the check
// and the swap. It returns which rows changed.
func (r *recompactor) write(
	ctx context.Context,
	column recompactColumn,
	ready []pendingRewrite,
) (map[uuid.UUID]bool, error) {
	changed := make(map[uuid.UUID]bool, len(ready))

	err := repositories.Use(r.database.GormDB).Transaction(
		func(tx *repositories.Query) error {
			eligible, err := stillRecompactable(ctx, tx, ready)
			if err != nil {
				return err
			}

			if err := storeBlobs(ctx, tx, eligible); err != nil {
				return err
			}

			for _, item := range eligible {
				affected, err := column.update(ctx, tx, item.id,
					item.stored, item.compacted)
				if err != nil {
					return ctxerrors.Wrapf(err, "rewrite %s", column.name)
				}

				changed[item.id] = affected > 0
			}

			return nil
		})
	if err != nil {
		return nil, ctxerrors.Wrapf(err, "write %s batch", column.name)
	}

	return changed, nil
}

// stillRecompactable returns the rewrites whose execution is still in a state
// Recompact may rewrite, read inside the write transaction. A rewrite with no
// execution is kept.
func stillRecompactable(
	ctx context.Context,
	tx *repositories.Query,
	ready []pendingRewrite,
) ([]pendingRewrite, error) {
	scoped := make([]driver.Valuer, 0, len(ready))
	seen := map[uuid.UUID]struct{}{}

	for _, item := range ready {
		if item.execution == uuid.Nil {
			continue
		}

		if _, ok := seen[item.execution]; ok {
			continue
		}

		seen[item.execution] = struct{}{}
		scoped = append(scoped, item.execution)
	}

	if len(scoped) == 0 {
		return ready, nil
	}

	repository := tx.Execution

	found, err := repository.WithContext(ctx).
		Select(repository.ID).
		Where(repository.ID.In(scoped...),
			repository.State.In(recompactableStates()...)).
		Find()
	if err != nil {
		return nil, ctxerrors.Wrap(err, "check execution states to recompact")
	}

	allowed := make(map[uuid.UUID]struct{}, len(found))
	for _, execution := range found {
		allowed[execution.ID] = struct{}{}
	}

	eligible := make([]pendingRewrite, 0, len(ready))

	for _, item := range ready {
		if item.execution != uuid.Nil {
			if _, ok := allowed[item.execution]; !ok {
				continue
			}
		}

		eligible = append(eligible, item)
	}

	return eligible, nil
}

func storeBlobs(
	ctx context.Context,
	tx *repositories.Query,
	ready []pendingRewrite,
) error {
	rows := make([]*models.ContentBlob, 0, len(ready))
	seen := map[string]struct{}{}

	for _, item := range ready {
		for _, blob := range item.blobs {
			if _, ok := seen[blob.Hash]; ok {
				continue
			}

			seen[blob.Hash] = struct{}{}
			rows = append(rows, &models.ContentBlob{
				Hash: blob.Hash, Data: blob.Data,
			})
		}
	}

	if len(rows) == 0 {
		return nil
	}

	err := tx.ContentBlob.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		CreateInBatches(rows, recompactBlobBatch)
	if err != nil {
		return ctxerrors.Wrap(err, "store recompacted blobs")
	}

	return nil
}

// recompactColumns lists every compacted column. The session store writes
// each through compactColumn, and the expansion callback in package db reads
// each back, so this is the same set.
func recompactColumns() []recompactColumn {
	return []recompactColumn{
		{"executions.context_json", queryExecutionContext, updateExecution},
		{
			"execution_activities.input_json", queryActivityInput,
			updateActivityInput,
		},
		{
			"execution_activities.output_json", queryActivityOutput,
			updateActivityOutput,
		},
		{
			"execution_activities.context_json", queryActivityContext,
			updateActivityContext,
		},
		{
			"execution_events.payload_json", queryExecutionEventPayload,
			updateExecutionEvent,
		},
		{
			"model_runs.response_messages_json", queryModelRunResponse,
			updateModelRun,
		},
		{
			"model_calls.request_messages_json", queryModelCallRequest,
			updateModelCall,
		},
	}
}

// The updates use UpdateColumnSimple, which leaves updated_at alone: an
// execution's updated_at is when it last changed, not when it was recompacted.

func updateExecution(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.Execution

	info, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(id), repository.ContextJSON.Eq(stored)).
		UpdateColumnSimple(repository.ContextJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateActivityInput(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ExecutionActivity

	info, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(id), repository.InputJSON.Eq(stored)).
		UpdateColumnSimple(repository.InputJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateActivityOutput(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ExecutionActivity

	info, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(id), repository.OutputJSON.Eq(stored)).
		UpdateColumnSimple(repository.OutputJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateActivityContext(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ExecutionActivity

	info, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(id), repository.ContextJSON.Eq(stored)).
		UpdateColumnSimple(repository.ContextJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateExecutionEvent(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ExecutionEvent

	info, err := repository.WithContext(ctx).
		Where(repository.ID.Eq(id), repository.PayloadJSON.Eq(stored)).
		UpdateColumnSimple(repository.PayloadJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateModelRun(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ModelRun

	info, err := repository.WithContext(ctx).
		Where(
			repository.ID.Eq(id),
			repository.ResponseMessagesJSON.Eq(stored),
		).
		UpdateColumnSimple(repository.ResponseMessagesJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func updateModelCall(
	ctx context.Context,
	tx *repositories.Query,
	id uuid.UUID,
	stored, compacted string,
) (int64, error) {
	repository := tx.ModelCall

	info, err := repository.WithContext(ctx).
		Where(
			repository.ID.Eq(id),
			repository.RequestMessagesJSON.Eq(stored),
		).
		UpdateColumnSimple(repository.RequestMessagesJSON.Value(compacted))

	return info.RowsAffected, wrapUpdate(err)
}

func wrapUpdate(err error) error {
	if err != nil {
		return ctxerrors.Wrap(err, "update compacted column")
	}

	return nil
}
