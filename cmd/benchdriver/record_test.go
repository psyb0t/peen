package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	controlclient "github.com/psyb0t/peen/internal/pkg/control/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// feedPage is what the stub feed endpoint answers for one cursor.
type feedPage struct {
	status     int
	items      int
	firstSeq   int64
	hasMore    bool
	nextCursor int64
}

func feedClient(
	t *testing.T,
	sessionID uuid.UUID,
	pages map[int64]feedPage,
) (*controlclient.Client, *[]int64) {
	t.Helper()

	var (
		mutex   sync.Mutex
		cursors []int64
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/session/feed", func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		cursor, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
		assert.NoError(t, err)

		mutex.Lock()
		cursors = append(cursors, cursor)
		mutex.Unlock()

		page, known := pages[cursor]
		if !known {
			page = feedPage{status: http.StatusInternalServerError}
		}

		if page.status == 0 {
			page.status = http.StatusOK
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(page.status)

		if page.status != http.StatusOK {
			_, _ = w.Write([]byte(`{"code":"INTERNAL_ERROR","message":"x"}`))

			return
		}

		items := make([]map[string]any, 0, page.items)
		for index := range page.items {
			item := map[string]any{
				"id":        uuid.NewString(),
				"type":      "turn.completed",
				"data":      map[string]any{"n": index},
				"createdAt": time.Unix(0, 0).UTC().Format(time.RFC3339),
				"sequence":  page.firstSeq + int64(index),
				"sessionId": sessionID.String(),
			}
			if index == 0 {
				item["requestId"] = uuid.NewString()
			}

			items = append(items, item)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"hasMore":    page.hasMore,
			"head":       page.nextCursor,
			"items":      items,
			"limit":      100,
			"nextCursor": page.nextCursor,
		})
	})

	stub := httptest.NewServer(mux)
	t.Cleanup(stub.Close)

	client, err := controlclient.New(controlclient.Options{
		ListenAddress: strings.TrimPrefix(stub.URL, "http://"),
		HTTPClient:    stub.Client(),
	})
	require.NoError(t, err)

	return client, &cursors
}

func readFrames(t *testing.T, path string) []storedFrame {
	t.Helper()

	file, err := os.Open(path)
	require.NoError(t, err)

	defer func() { require.NoError(t, file.Close()) }()

	var frames []storedFrame

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		frame := storedFrame{}
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &frame))

		frames = append(frames, frame)
	}

	require.NoError(t, scanner.Err())

	return frames
}

func TestDumpFeedWritesEveryPageOldestFirst(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, cursors := feedClient(t, sessionID, map[int64]feedPage{
		0: {items: 2, firstSeq: 1, hasMore: true, nextCursor: 2},
		2: {items: 1, firstSeq: 3, nextCursor: 3},
	})
	path := filepath.Join(t.TempDir(), "frames.jsonl")

	written, err := dumpFeed(t.Context(), client, sessionID, path)

	require.NoError(t, err)
	assert.Equal(t, 3, written)
	assert.Equal(t, []int64{0, 2}, *cursors)

	frames := readFrames(t, path)
	require.Len(t, frames, 3)

	for index, frame := range frames {
		assert.EqualValues(t, index+1, frame.Metadata.Sequence)
		assert.Equal(t, sessionID.String(), frame.Metadata.SessionID)
	}

	assert.NotNil(t, frames[0].Metadata.RequestID)
	assert.Nil(t, frames[1].Metadata.RequestID)
}

func TestDumpFeedOfAnEmptyFeedWritesAnEmptyFile(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, _ := feedClient(t, sessionID, map[int64]feedPage{0: {}})
	path := filepath.Join(t.TempDir(), "frames.jsonl")

	written, err := dumpFeed(t.Context(), client, sessionID, path)

	require.NoError(t, err)
	assert.Zero(t, written)
	assert.Empty(t, readFrames(t, path))
}

func TestDumpFeedStopsWhenTheCursorDoesNotAdvance(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, cursors := feedClient(t, sessionID, map[int64]feedPage{
		0: {items: 1, firstSeq: 1, hasMore: true, nextCursor: 0},
	})
	path := filepath.Join(t.TempDir(), "frames.jsonl")

	written, err := dumpFeed(t.Context(), client, sessionID, path)

	require.NoError(t, err)
	assert.Equal(t, 1, written)
	assert.Equal(t, []int64{0}, *cursors, "a stuck cursor is not requested again")
}

func TestDumpFeedKeepsWhatItWroteWhenALaterPageFails(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, _ := feedClient(t, sessionID, map[int64]feedPage{
		0: {items: 2, firstSeq: 1, hasMore: true, nextCursor: 2},
		2: {status: http.StatusInternalServerError},
	})
	path := filepath.Join(t.TempDir(), "frames.jsonl")

	written, err := dumpFeed(t.Context(), client, sessionID, path)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "read the session feed")
	assert.Equal(t, 2, written)
	assert.Len(t, readFrames(t, path), 2)
}

func TestDumpFeedRefusesAnUnwritablePath(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, cursors := feedClient(t, sessionID, map[int64]feedPage{0: {}})
	path := filepath.Join(t.TempDir(), "missing-directory", "frames.jsonl")

	written, err := dumpFeed(t.Context(), client, sessionID, path)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "create the frames file")
	assert.Zero(t, written)
	assert.Empty(t, *cursors, "nothing is read when the file cannot be made")
}

func TestDumpFeedStopsWithItsContext(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	client, _ := feedClient(t, sessionID, map[int64]feedPage{0: {}})
	path := filepath.Join(t.TempDir(), "frames.jsonl")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := dumpFeed(ctx, client, sessionID, path)

	require.Error(t, err)
}
