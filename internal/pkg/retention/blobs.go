package retention

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/db"
)

const (
	// DefaultBlobGrace is how long a written blob is protected, and how long
	// after startup nothing is swept. A writer stores its blobs before the
	// row that names them commits, and a workflow payload is written after
	// its blobs, so a blob without a reference may be one that is about to
	// get one.
	DefaultBlobGrace = 10 * time.Minute

	// maxSweepAge is how old a sweep's mark may be when it deletes. The
	// recent-write set only reaches back a few hours, and a mark older than
	// this is a view of a database that has moved on.
	maxSweepAge = time.Hour

	sweepScanPage    = 200
	sweepVisitChunk  = 500
	sweepDeleteBatch = 500
	hashLength       = 64
	minimumBase64Len = 8
)

// ErrSweepNotReady is returned when a sweep is asked for before the grace
// period since the database was opened has passed. Blobs written by an
// earlier process are not in the recent-write set, so they are protected only
// by waiting. It is joined with commerr.ErrInvalidState.
var ErrSweepNotReady = errors.New(
	"blob sweep waits for the grace period after startup")

// Each query pages one table by rowid and returns the text columns that can
// name a blob. A column that holds a compacted document names blobs by
// reference. images_json names image blobs. Both are read as stored, never
// expanded, and the hashes in them are found by text, so a reference of any
// shape is marked, a hash inside a blob included.
const (
	sweepExecutions = `SELECT rowid, context_json FROM executions
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepActivities = `SELECT rowid, input_json, COALESCE(output_json, ''),
context_json FROM execution_activities
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepExecutionEvents = `SELECT rowid, payload_json FROM execution_events
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepModelRuns = `SELECT rowid, response_messages_json FROM model_runs
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepModelCalls = `SELECT rowid, request_messages_json FROM model_calls
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepMessages = `SELECT rowid, images_json FROM messages
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepAgentRunMessages = `SELECT rowid, images_json FROM agent_run_messages
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	sweepInboxMessages = `SELECT rowid, images_json
FROM execution_inbox_messages
WHERE rowid > ? ORDER BY rowid LIMIT ?`

	// markWorkflowPayloads reads go-workflows' event attributes. Each is
	// the JSON of an event's fields, and a payload field is a byte slice, so
	// it is base64 inside that JSON.
	markWorkflowPayloads = `SELECT rowid, data FROM attributes
WHERE rowid > ? ORDER BY rowid LIMIT ?`
)

// SweepDeps is what SweepBlobs needs.
type SweepDeps struct {
	// Database is the open peen.db handle, which owns content_blobs.
	Database *db.Handle
	// Workflows is the open workflows.db. It is required: payloads there name
	// blobs, and a sweep that did not read them would delete those blobs.
	Workflows *db.WorkflowStorage
	// Grace overrides DefaultBlobGrace.
	Grace time.Duration
}

// SweepResult counts one SweepBlobs call.
type SweepResult struct {
	// Marked is the number of distinct hashes found reachable.
	Marked int
	// Scanned is the number of stored blobs looked at.
	Scanned int
	// Protected is the number of unreferenced blobs kept because they were
	// written within the grace period.
	Protected int
	// Deleted is the number of blobs removed.
	Deleted int
	// More is true when the limit stopped the sweep with blobs left to look
	// at, so another call may delete more.
	More bool
	// Expired is true when the mark grew too old to trust before the sweep
	// finished. Nothing more was deleted.
	Expired bool
}

// SweepBlobs deletes blobs that nothing references, at most limit per call.
//
// It first marks every hash reachable from the compacted columns and image
// lists of peen.db and from the payloads in workflows.db, then follows
// references from blob to blob. A hash is any run of exactly 64 hex digits in
// the stored text, so the marker form, the image form, and a hash quoted in
// text are all found; a stray hash only keeps one blob longer. Then it walks
// the blob table and deletes the unmarked ones that were not written within
// the grace period.
//
// A sweep that cannot finish its mark, because of an error or a cancelled
// context, deletes nothing. It returns ErrSweepNotReady before the grace
// period since the database was opened has passed, joined with
// commerr.ErrInvalidState. The marks are read through
// the reader pools, so the writer connection is held only by the delete
// batches, each a short transaction.
func SweepBlobs(
	ctx context.Context,
	deps SweepDeps,
	limit int,
) (SweepResult, error) {
	grace, err := checkSweep(deps, limit)
	if err != nil {
		return SweepResult{}, err
	}

	store := deps.Database.ContentBlobs()
	started := store.Now()

	if started.Sub(store.OpenedAt()) < grace {
		return SweepResult{}, ctxerrors.Wrap(
			errors.Join(ErrSweepNotReady, commerr.ErrInvalidState),
			"sweep blobs")
	}

	marks := &marker{marked: map[string]struct{}{}}

	if err := marks.markRows(ctx, deps); err != nil {
		return SweepResult{}, err
	}

	if err := marks.markBlobs(ctx, deps); err != nil {
		return SweepResult{}, err
	}

	result := SweepResult{Marked: len(marks.marked)}

	err = sweepUnmarked(ctx, deps, marks.marked,
		started, started.Add(-grace), limit, &result)

	return result, err
}

func checkSweep(deps SweepDeps, limit int) (time.Duration, error) {
	if deps.Database == nil || deps.Database.GormDB == nil {
		return 0, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "sweep database handle")
	}

	if deps.Workflows == nil {
		return 0, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "sweep workflow storage")
	}

	if !deps.Database.ContentBlobs().TracksWrites() {
		return 0, ctxerrors.Wrap(
			commerr.ErrInvalidState, "sweep needs the recent-write set")
	}

	if limit <= 0 {
		return 0, ctxerrors.Wrap(
			commerr.ErrInvalidArgument, "sweep limit must be positive")
	}

	grace := deps.Grace
	if grace <= 0 {
		grace = DefaultBlobGrace
	}

	return grace, nil
}

// marker collects the hashes a database refers to.
type marker struct {
	marked map[string]struct{}
	// pending holds marked hashes whose blob has not been read yet.
	pending []string
}

func (m *marker) add(hash string) {
	if _, ok := m.marked[hash]; ok {
		return
	}

	m.marked[hash] = struct{}{}
	m.pending = append(m.pending, hash)
}

func (m *marker) addText(text []byte) {
	findHashes(text, m.add)
}

// markRows marks the hashes named by every row that can name one.
func (m *marker) markRows(ctx context.Context, deps SweepDeps) error {
	sessions := deps.Database.ReadDB()

	for _, query := range []string{
		sweepExecutions, sweepActivities, sweepExecutionEvents,
		sweepModelRuns, sweepModelCalls, sweepMessages,
		sweepAgentRunMessages, sweepInboxMessages,
	} {
		if err := m.markTable(ctx, sessions, query, m.addText); err != nil {
			return err
		}
	}

	return m.markTable(ctx, deps.Workflows.ReadDB(),
		markWorkflowPayloads, m.addAttributes)
}

// markTable pages through one query and passes every text column of every
// row to addText.
func (m *marker) markTable(
	ctx context.Context,
	reads *sql.DB,
	query string,
	addText func([]byte),
) error {
	var after int64

	for {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "mark stopped")
		}

		last, count, err := m.markPage(ctx, reads, query, after, addText)
		if err != nil {
			return err
		}

		if count < sweepScanPage {
			return nil
		}

		after = last
	}
}

func (m *marker) markPage(
	ctx context.Context,
	reads *sql.DB,
	query string,
	after int64,
	addText func([]byte),
) (int64, int, error) {
	rows, err := reads.QueryContext(ctx, query, after, sweepScanPage)
	if err != nil {
		return 0, 0, ctxerrors.Wrap(err, "read rows to mark")
	}

	defer closeRows(ctx, rows)

	columns, err := rows.Columns()
	if err != nil {
		return 0, 0, ctxerrors.Wrap(err, "read mark columns")
	}

	var (
		last  int64
		count int
	)

	for rows.Next() {
		texts := make([][]byte, len(columns)-1)
		targets := make([]any, 0, len(columns))
		targets = append(targets, &last)

		for index := range texts {
			targets = append(targets, &texts[index])
		}

		if err := rows.Scan(targets...); err != nil {
			return 0, 0, ctxerrors.Wrap(err, "scan row to mark")
		}

		for _, text := range texts {
			addText(text)
		}

		count++
	}

	if err := rows.Err(); err != nil {
		return 0, 0, ctxerrors.Wrap(err, "iterate rows to mark")
	}

	return last, count, nil
}

// addAttributes marks the hashes in one workflow event's attributes. The
// JSON holds payloads as base64 strings, which hide the references, so every
// string is searched as it is and, when it decodes, as bytes.
func (m *marker) addAttributes(data []byte) {
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		m.addText(data)

		return
	}

	m.addValue(document)
}

func (m *marker) addValue(value any) {
	switch typed := value.(type) {
	case string:
		m.addText([]byte(typed))

		if len(typed) >= minimumBase64Len {
			decoded, err := base64.StdEncoding.DecodeString(typed)
			if err == nil {
				m.addText(decoded)
			}
		}
	case []any:
		for _, item := range typed {
			m.addValue(item)
		}
	case map[string]any:
		for key, item := range typed {
			m.addText([]byte(key))
			m.addValue(item)
		}
	}
}

// markBlobs follows references from every marked blob to the blobs inside it
// until nothing new turns up.
func (m *marker) markBlobs(ctx context.Context, deps SweepDeps) error {
	store := deps.Database.ContentBlobs()

	for len(m.pending) > 0 {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "mark stopped")
		}

		count := min(len(m.pending), sweepVisitChunk)
		chunk := slices.Clone(m.pending[:count])
		m.pending = m.pending[count:]

		err := store.VisitContentBlobs(ctx, chunk,
			func(_ string, data []byte) { m.addText(data) })
		if err != nil {
			return ctxerrors.Wrap(err, "follow blob references")
		}
	}

	return nil
}

// sweepUnmarked walks the blob table in hash order and deletes the blobs that
// are unmarked and not recent.
func sweepUnmarked(
	ctx context.Context,
	deps SweepDeps,
	marked map[string]struct{},
	started time.Time,
	protectedSince time.Time,
	limit int,
	result *SweepResult,
) error {
	store := deps.Database.ContentBlobs()
	after := ""

	for result.Deleted < limit {
		if err := ctx.Err(); err != nil {
			return ctxerrors.Wrap(err, "sweep stopped")
		}

		hashes, err := store.ListContentBlobHashes(ctx, after, sweepScanPage)
		if err != nil {
			return ctxerrors.Wrap(err, "list blobs to sweep")
		}

		if len(hashes) == 0 {
			return nil
		}

		after = hashes[len(hashes)-1]
		result.Scanned += len(hashes)

		doomed := unmarked(hashes, marked)
		if len(doomed) == 0 {
			continue
		}

		if store.Now().Sub(started) > maxSweepAge {
			result.Expired = true

			return nil
		}

		room := min(limit-result.Deleted, sweepDeleteBatch)
		doomed = doomed[:min(len(doomed), room)]

		deleted, kept, err := store.DeleteContentBlobs(ctx, doomed,
			protectedSince)
		if err != nil {
			return ctxerrors.Wrap(err, "delete unreferenced blobs")
		}

		result.Deleted += deleted
		result.Protected += kept
	}

	result.More = true

	ctxscope.GetLogger(ctx).Debug("blob sweep reached its limit",
		"deleted", result.Deleted)

	return nil
}

func unmarked(hashes []string, marked map[string]struct{}) []string {
	doomed := make([]string, 0, len(hashes))

	for _, hash := range hashes {
		if _, ok := marked[hash]; !ok {
			doomed = append(doomed, hash)
		}
	}

	return doomed
}

// findHashes calls found with every run of exactly 64 hex digits in text, in
// lowercase. A longer run, such as the digest of another algorithm, is not a
// blob hash.
func findHashes(text []byte, found func(string)) {
	run := 0

	for index := 0; index <= len(text); index++ {
		if index < len(text) && isHexDigit(text[index]) {
			run++

			continue
		}

		if run == hashLength {
			found(string(bytes.ToLower(text[index-run : index])))
		}

		run = 0
	}
}

func isHexDigit(char byte) bool {
	return char >= '0' && char <= '9' ||
		char >= 'a' && char <= 'f' ||
		char >= 'A' && char <= 'F'
}
