package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/psyb0t/ctxerrors/commerr"
	controlclient "github.com/psyb0t/peen/internal/pkg/control/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	benchScriptMode    = 0o700
	benchStartDeadline = 30 * time.Second
	benchFastExitBound = 15 * time.Second
	benchShortReady    = 400 * time.Millisecond
	benchClientTimeout = 100 * time.Millisecond
	benchSleepScript   = "#!/bin/sh\nexec sleep 300\n"
	benchExitScript    = "#!/bin/sh\nexit 1\n"
	benchTestIteration = 2
	benchOddIteration  = 1
)

func newScriptController(
	t *testing.T,
	script string,
	ready time.Duration,
) *controller {
	t.Helper()

	directory := t.TempDir()
	binary := filepath.Join(directory, "controller.sh")
	require.NoError(t, os.WriteFile(binary, []byte(script), benchScriptMode))

	client, err := controlclient.New(controlclient.Options{
		// Port zero is never listening.
		ListenAddress: "127.0.0.1:0",
		HTTPClient:    &http.Client{Timeout: benchClientTimeout},
	})
	require.NoError(t, err)

	record, err := openRecorder(filepath.Join(directory, "driver.jsonl"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, record.close()) })

	instance := newController(
		binary, filepath.Join(directory, "runtime.log"), client, record,
	)
	instance.readyTimeout = ready

	return instance
}

func TestControllerStartFailsAtOnceWhenTheProcessExits(t *testing.T) {
	t.Parallel()

	instance := newScriptController(t, benchExitScript, readyTimeout)

	ctx, cancel := context.WithTimeout(t.Context(), benchStartDeadline)
	defer cancel()

	started := time.Now()
	err := instance.start(ctx)

	require.ErrorIs(t, err, commerr.ErrTerminated)
	assert.Less(t, time.Since(started), benchFastExitBound)
	assert.False(t, instance.isRunning())
}

func TestControllerStartKillsAProcessThatNeverBecomesReady(t *testing.T) {
	t.Parallel()

	instance := newScriptController(t, benchSleepScript, benchShortReady)

	ctx, cancel := context.WithTimeout(t.Context(), benchStartDeadline)
	defer cancel()

	err := instance.start(ctx)
	require.ErrorIs(t, err, commerr.ErrTimeout)

	pid := instance.pid()
	require.NotZero(t, pid)
	assert.False(t, instance.isRunning())
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestIsWorkerUsesTheConfiguredBinary(t *testing.T) {
	t.Parallel()

	assert.True(t, isWorker([]string{"/opt/bench/peen-test", workerCommand}, "/opt/bench/peen-test"))
	assert.True(t, isWorker([]string{"peen-test", workerCommand}, "/elsewhere/peen-test"))
	assert.False(t, isWorker([]string{"/usr/local/bin/peen", workerCommand}, "/opt/bench/peen-test"))
	assert.False(t, isWorker([]string{"peen-test", "run"}, "peen-test"))
	assert.False(t, isWorker(nil, "peen-test"))

	processes := []processInfo{
		{PID: 10, ParentPID: 1, Args: []string{"peen-test", "run"}},
		{PID: 11, ParentPID: 10, Args: []string{"peen-test", workerCommand}},
	}
	found := workers(processes, 10, "peen-test")
	require.Len(t, found, 1)
	assert.Equal(t, 11, found[0].PID)
}

func TestControllerProcessCarriesItsCommand(t *testing.T) {
	t.Parallel()

	processes := []processInfo{
		{PID: 10, ParentPID: 1, Args: []string{"/usr/local/bin/peen", "run"}},
	}

	assert.Equal(t, processes[0], controllerProcess(processes, 10))
	assert.Equal(t, processInfo{PID: 99}, controllerProcess(processes, 99))

	sample, err := takeSample(os.Getpid(), "peen")
	require.NoError(t, err)
	require.NotEmpty(t, sample.Processes)
	assert.NotEmpty(t, sample.Processes[0].Command)
	assert.Equal(t, os.Getpid(), sample.Processes[0].PID)
}

func TestExpandIterationAppliesEveryNthBelowAParallelStep(t *testing.T) {
	t.Parallel()

	steps := []step{{
		Op: opParallel,
		Steps: []step{{
			Op:   opSend,
			Kill: &kill{Target: killTargetWorker, AfterToolUses: 1, EveryNth: 2},
		}},
	}}

	odd := expandIteration(steps, benchOddIteration)
	assert.Nil(t, odd[0].Steps[0].Kill, "iteration 1 is not a multiple of 2")

	even := expandIteration(steps, benchTestIteration)
	require.NotNil(t, even[0].Steps[0].Kill)
	assert.Equal(t, killTargetWorker, even[0].Steps[0].Kill.Target)

	assert.NotNil(t, steps[0].Steps[0].Kill, "the scenario is not modified")
}

func TestExpandIterationLeavesANestedRepeatsKillsToThatRepeat(t *testing.T) {
	t.Parallel()

	steps := []step{{
		Op: opRepeat,
		Steps: []step{{
			Op:   opSend,
			Kill: &kill{Target: killTargetWorker, AfterToolUses: 1, EveryNth: 2},
		}},
	}}

	expanded := expandIteration(steps, benchOddIteration)

	assert.NotNil(t, expanded[0].Steps[0].Kill)
}

func TestExpandIterationReplacesTheTokenInEveryTextField(t *testing.T) {
	t.Parallel()

	steps := []step{
		{
			Op:      opExec,
			Command: []string{"touch", "/tmp/file-{i}"},
		},
		{
			Op:      opSend,
			Answers: []string{"answer {i}"},
			Kill:    &kill{Target: killTargetWorker, OnFile: "/tmp/mark-{i}"},
		},
	}

	expanded := expandIteration(steps, 7)

	assert.Equal(t, []string{"touch", "/tmp/file-7"}, expanded[0].Command)
	assert.Equal(t, []string{"answer 7"}, expanded[1].Answers)
	assert.Equal(t, "/tmp/mark-7", expanded[1].Kill.OnFile)

	assert.Equal(t, []string{"touch", "/tmp/file-{i}"}, steps[0].Command)
	assert.Equal(t, "/tmp/mark-{i}", steps[1].Kill.OnFile)
}

func TestValidateSendRefusesADisconnectThatDropsItsKillOrAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		current step
		wantErr bool
	}{
		{
			name: "kill before the disconnect",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 3,
				Kill: &kill{Target: killTargetWorker, AfterToolUses: 2},
			},
		},
		{
			name: "kill at the disconnect",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 3,
				Kill: &kill{Target: killTargetWorker, AfterToolUses: 3},
			},
		},
		{
			name: "kill after the disconnect",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 2,
				Kill: &kill{Target: killTargetWorker, AfterToolUses: 3},
			},
			wantErr: true,
		},
		{
			name: "random kill range reaching past the disconnect",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 3,
				Kill: &kill{
					Target: killTargetWorker, AfterToolUses: 1,
					AfterToolUsesMax: 5,
				},
			},
			wantErr: true,
		},
		{
			name: "file kill does not count tools",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 1,
				Kill: &kill{Target: killTargetWorker, OnFile: "/tmp/x"},
			},
		},
		{
			name: "answers with a disconnect",
			current: step{
				Op: opSend, Message: "go", DisconnectAfterToolUses: 1,
				Answers: []string{"yes"},
			},
			wantErr: true,
		},
		{
			name: "answers without a disconnect",
			current: step{
				Op: opSend, Message: "go", Answers: []string{"yes"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			current := test.current
			err := validateSend(&current)

			if test.wantErr {
				require.ErrorIs(t, err, commerr.ErrValidationFailed)

				return
			}

			require.NoError(t, err)
		})
	}
}
