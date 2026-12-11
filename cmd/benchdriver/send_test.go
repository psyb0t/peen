package main

import (
	"bufio"
	"bytes"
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
	"github.com/gorilla/websocket"
	controlclient "github.com/psyb0t/peen/internal/pkg/control/client"
	"github.com/psyb0t/peen/internal/pkg/http/wsapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	benchNoBinary      = "/nonexistent/benchtest-binary"
	benchSessionName   = "main"
	benchRequestID     = "11111111-1111-4111-8111-111111111111"
	benchFrameSequence = 7
)

// scriptedFrame is one frame the stub turn server writes. A frame with
// waitReply holds the turn until the driver replies, and closeAfter cuts the
// socket after the frame.
type scriptedFrame struct {
	typ        string
	data       any
	waitReply  bool
	closeAfter bool
}

type turnServer struct {
	frames []scriptedFrame

	mutex   sync.Mutex
	replies []string
}

func (s *turnServer) receivedReplies() []string {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	return append([]string(nil), s.replies...)
}

func (s *turnServer) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()

	upgrader := websocket.Upgrader{
		Subprotocols: []string{"peen.v1"},
		CheckOrigin:  func(*http.Request) bool { return true },
	}

	socket, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		t.Error(err)

		return
	}

	defer func() { _ = socket.Close() }()

	message := wsapi.MessageSend{}
	if err := socket.ReadJSON(&message); err != nil {
		t.Error(err)

		return
	}

	for index, frame := range s.frames {
		triggeredBy := ""
		if strings.HasPrefix(frame.typ, "message.") {
			triggeredBy = message.ID
		}

		err := socket.WriteJSON(map[string]any{
			"type":        frame.typ,
			"data":        frame.data,
			"triggeredBy": triggeredBy,
			"metadata": map[string]any{
				"requestId": benchRequestID,
				"sequence":  index + 1,
			},
		})
		if err != nil {
			return
		}

		if frame.waitReply {
			reply := wsapi.MessageSend{}
			if err := socket.ReadJSON(&reply); err != nil {
				return
			}

			s.mutex.Lock()
			s.replies = append(s.replies, reply.Data.Message)
			s.mutex.Unlock()
		}

		if frame.closeAfter {
			return
		}
	}
}

type benchFixture struct {
	runner *runner
	events string
}

// newBenchRunner returns a runner whose client talks to a stub controller
// serving server's scripted turn and a cancel endpoint answering cancelStatus.
func newBenchRunner(
	t *testing.T,
	server *turnServer,
	cancelStatus int,
) benchFixture {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1", func(w http.ResponseWriter, r *http.Request) {
		server.serve(t, w, r)
	})
	mux.HandleFunc("/api/v1/session/cancel", func(
		w http.ResponseWriter,
		_ *http.Request,
	) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(cancelStatus)
		_, _ = w.Write([]byte(`{"cancelled":true}`))
	})

	stub := httptest.NewServer(mux)
	t.Cleanup(stub.Close)

	client, err := controlclient.New(controlclient.Options{
		ListenAddress: strings.TrimPrefix(stub.URL, "http://"),
		HTTPClient:    stub.Client(),
	})
	require.NoError(t, err)

	directory := t.TempDir()
	eventsPath := filepath.Join(directory, "driver.jsonl")

	record, err := openRecorder(eventsPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, record.close()) })

	return benchFixture{
		runner: &runner{
			client: client,
			control: newController(
				benchNoBinary,
				filepath.Join(directory, "runtime.log"),
				client,
				record,
			),
			record:    record,
			sessions:  map[string]uuid.UUID{benchSessionName: uuid.New()},
			outputDir: directory,
			random:    newTestRandom(1),
		},
		events: eventsPath,
	}
}

func readDriverEvents(t *testing.T, path string) []driverEvent {
	t.Helper()

	file, err := os.Open(path)
	require.NoError(t, err)

	defer func() { require.NoError(t, file.Close()) }()

	var found []driverEvent

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		event := driverEvent{}
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &event))

		found = append(found, event)
	}

	require.NoError(t, scanner.Err())

	return found
}

func eventNames(events []driverEvent) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Event)
	}

	return names
}

func toolFrame(name string) scriptedFrame {
	return scriptedFrame{typ: frameToolUse, data: map[string]any{"name": name}}
}

func startedFrame() scriptedFrame {
	return scriptedFrame{typ: "turn.started", data: map[string]any{}}
}

func completedFrames() []scriptedFrame {
	return []scriptedFrame{
		{typ: frameTurnCompleted, data: map[string]any{}},
		{typ: "message.completed", data: map[string]any{"queued": false}},
	}
}

func sendStep(extra func(*step)) step {
	current := step{
		Op:      opSend,
		Session: benchSessionName,
		Message: "go",
		Label:   "turn",
	}
	if extra != nil {
		extra(&current)
	}

	return current
}

func lastEvent(t *testing.T, events []driverEvent, name string) driverEvent {
	t.Helper()

	for index := len(events) - 1; index >= 0; index-- {
		if events[index].Event == name {
			return events[index]
		}
	}

	t.Fatalf("no %s event in %v", name, eventNames(events))

	return driverEvent{}
}

func TestSendRunsATurnAndRecordsItsOutcome(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: append([]scriptedFrame{
		startedFrame(), toolFrame("readFile"), toolFrame("runCommand"),
	}, completedFrames()...)}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	require.NoError(t, fixture.runner.send(t.Context(), sendStep(nil)))

	finished := lastEvent(t, readDriverEvents(t, fixture.events), "turn.finished")
	assert.EqualValues(t, 2, finished.Detail["toolUses"])
	assert.Equal(t, "completed", finished.Detail["outcome"])
	assert.Equal(t, false, finished.Detail["killed"])
}

func TestSendAnswersQuestionsInOrderAndReportsTheOnesLeftOver(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: append([]scriptedFrame{
		startedFrame(),
		{typ: frameQuestionAsked, data: map[string]any{}, waitReply: true},
		{typ: frameQuestionAsked, data: map[string]any{}},
	}, completedFrames()...)}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	current := sendStep(func(s *step) { s.Answers = []string{"first"} })

	require.NoError(t, fixture.runner.send(t.Context(), current))

	assert.Equal(t, []string{"first"}, server.receivedReplies())
	assert.Contains(t,
		eventNames(readDriverEvents(t, fixture.events)), "question.unanswered")
}

func TestSendFiresItsPlannedKillOnceAndRecordsAFailedKill(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: append([]scriptedFrame{
		startedFrame(), toolFrame("a"), toolFrame("b"), toolFrame("c"),
	}, completedFrames()...)}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	current := sendStep(func(s *step) {
		s.Kill = &kill{Target: killTargetWorker, AfterToolUses: 2}
	})

	require.NoError(t, fixture.runner.send(t.Context(), current))

	events := readDriverEvents(t, fixture.events)
	names := eventNames(events)
	assert.Equal(t, 1, countOf(names, "kill.failed"),
		"no worker runs, so the kill fails, once")
	assert.Equal(t, 1, countOf(names, "kill.planned"))

	finished := lastEvent(t, events, "turn.finished")
	assert.Equal(t, true, finished.Detail["killed"])
}

func countOf(names []string, name string) int {
	count := 0

	for _, candidate := range names {
		if candidate == name {
			count++
		}
	}

	return count
}

func TestSendStopKillRecordsAFailedStop(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: append([]scriptedFrame{
		startedFrame(), toolFrame("a"),
	}, completedFrames()...)}
	fixture := newBenchRunner(t, server, http.StatusInternalServerError)

	current := sendStep(func(s *step) {
		s.Kill = &kill{Target: killTargetStop, AfterToolUses: 1}
	})

	require.NoError(t, fixture.runner.send(t.Context(), current))

	assert.Contains(t,
		eventNames(readDriverEvents(t, fixture.events)), "stop.failed")
}

func TestSendStopKillRecordsASuccessfulStop(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: append([]scriptedFrame{
		startedFrame(), toolFrame("a"),
	}, completedFrames()...)}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	current := sendStep(func(s *step) {
		s.Kill = &kill{Target: killTargetStop, AfterToolUses: 1}
	})

	require.NoError(t, fixture.runner.send(t.Context(), current))

	assert.Contains(t,
		eventNames(readDriverEvents(t, fixture.events)), "turn.stopped")
}

func TestSendFailsWhenTheSocketDropsWithoutAKill(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: []scriptedFrame{
		{typ: "turn.started", data: map[string]any{}, closeAfter: true},
	}}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	err := fixture.runner.send(t.Context(), sendStep(nil))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "run the turn")

	finished := lastEvent(t, readDriverEvents(t, fixture.events), "turn.finished")
	assert.NotEmpty(t, finished.Detail["err"])
}

func TestSendTreatsADroppedSocketAfterItsKillAsPlanned(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: []scriptedFrame{
		startedFrame(),
		{typ: frameToolUse, data: map[string]any{"name": "a"}, closeAfter: true},
	}}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	current := sendStep(func(s *step) {
		s.Kill = &kill{Target: killTargetWorker, AfterToolUses: 1}
	})

	require.NoError(t, fixture.runner.send(t.Context(), current))
}

func TestSendStopsWaitingWhenTheTurnTimesOut(t *testing.T) {
	t.Parallel()

	server := &turnServer{frames: []scriptedFrame{
		startedFrame(),
		{typ: frameQuestionAsked, data: map[string]any{}, waitReply: true},
	}}
	fixture := newBenchRunner(t, server, http.StatusAccepted)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	require.Error(t, fixture.runner.send(ctx, sendStep(nil)))
}

func newHandlerState(
	t *testing.T,
	configure func(*step),
	killAt int,
) (*sendState, benchFixture) {
	t.Helper()

	fixture := newBenchRunner(t, &turnServer{}, http.StatusAccepted)

	return &sendState{
		runner:  fixture.runner,
		current: sendStep(configure),
		killAt:  killAt,
	}, fixture
}

func toolUseFrame(name string, sequence int) controlclient.TurnFrame {
	return controlclient.TurnFrame{
		Type: frameToolUse,
		Data: json.RawMessage(`{"name":"` + name + `"}`),
		Raw: json.RawMessage(
			`{"metadata":{"sequence":` + strconv.Itoa(sequence) + `}}`,
		),
	}
}

func TestHandleCountsOnlyTheNamedToolAndKillsOnce(t *testing.T) {
	t.Parallel()

	state, fixture := newHandlerState(t, func(s *step) {
		s.Kill = &kill{
			Target: killTargetWorker, OnTool: "runCommand", AfterToolUses: 2,
		}
	}, 2)

	handler := state.handle(t.Context())

	for _, name := range []string{
		"readFile", "runCommand", "readFile", "runCommand", "runCommand",
	} {
		require.NoError(t, handler(nil, toolUseFrame(name, 1)))
	}

	state.killDone.Wait()

	assert.Equal(t, 3, state.toolUses)
	assert.True(t, state.isKilled)
	assert.Equal(t, 1,
		countOf(eventNames(readDriverEvents(t, fixture.events)), "kill.failed"))
}

func TestHandleDoesNotCountAToolFrameItCannotRead(t *testing.T) {
	t.Parallel()

	state, _ := newHandlerState(t, func(s *step) {
		s.Kill = &kill{
			Target: killTargetWorker, OnTool: "runCommand", AfterToolUses: 1,
		}
	}, 1)

	err := state.handle(t.Context())(nil, controlclient.TurnFrame{
		Type: frameToolUse,
		Data: json.RawMessage(`not json`),
	})

	require.NoError(t, err)
	assert.Zero(t, state.toolUses)
	assert.False(t, state.isKilled)
}

func TestHandleDisconnectsOnceAtTheConfiguredToolCount(t *testing.T) {
	t.Parallel()

	state, _ := newHandlerState(t, func(s *step) {
		s.DisconnectAfterToolUses = 2
	}, 0)

	handler := state.handle(t.Context())

	require.NoError(t, handler(nil, toolUseFrame("a", 1)))
	require.ErrorIs(t, handler(nil, toolUseFrame("a", 2)), errDisconnect)
	require.NoError(t, handler(nil, toolUseFrame("a", 3)))
}

func TestHandleTracksTheLastSequenceAndWritesLiveFrames(t *testing.T) {
	t.Parallel()

	state, _ := newHandlerState(t, nil, 0)

	live := &bytes.Buffer{}
	state.live = json.NewEncoder(live)

	handler := state.handle(t.Context())

	require.NoError(t, handler(nil, toolUseFrame("a", benchFrameSequence)))
	require.NoError(t, handler(nil, controlclient.TurnFrame{
		Type: "turn.started",
		Raw:  json.RawMessage(`not json`),
	}))

	assert.EqualValues(t, benchFrameSequence, state.lastSequence,
		"a frame without a readable sequence leaves the last one")

	lines := strings.Split(strings.TrimSpace(live.String()), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], `"phase":"first"`)
	assert.Contains(t, lines[0], `"sequence":7`)
	assert.Contains(t, lines[1], `"sequence":null`)
}

func TestHandleReportsAQuestionWithNoAnswerLeft(t *testing.T) {
	t.Parallel()

	state, fixture := newHandlerState(t, nil, 0)

	err := state.handle(t.Context())(nil, controlclient.TurnFrame{
		Type: frameQuestionAsked,
	})

	require.NoError(t, err)
	assert.Contains(t,
		eventNames(readDriverEvents(t, fixture.events)), "question.unanswered")
}

func TestKillPointWithoutATriggerDoesNotFire(t *testing.T) {
	t.Parallel()

	state, fixture := newHandlerState(t, nil, 0)

	handler := state.handle(t.Context())
	for range 3 {
		require.NoError(t, handler(nil, toolUseFrame("a", 1)))
	}

	state.killDone.Wait()

	assert.False(t, state.isKilled)
	assert.Zero(t,
		countOf(eventNames(readDriverEvents(t, fixture.events)), "kill.failed"))
}
