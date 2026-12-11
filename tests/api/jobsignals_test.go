//go:build integration

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	api "github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/tests/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	jobSignalWorkspacePrefix = "job-signal-"
	jobSignalMessage         = "start a long job that the api will stop"
	jobSignalOutputLine      = "job signal fixture ready"
	jobSignalCommand         = "echo '" + jobSignalOutputLine + "'; sleep 3600"
	jobSignalPurpose         = "api job signal fixture"
	jobSignalFinalAnswer     = "the long job started"
	jobSignalWait            = 30 * time.Second
	jobSignalPoll            = 200 * time.Millisecond
)

func sessionJobRequest(
	t *testing.T,
	method string,
	requestPath string,
	body []byte,
	sessionID uuid.UUID,
) *apiResponse {
	t.Helper()

	return apiRequest(t, method, requestPath, body,
		withHeader(authenticatedHeaders(), headerSessionID, sessionID.String()))
}

func sessionJob(t *testing.T, sessionID uuid.UUID, jobID uuid.UUID) api.Job {
	t.Helper()

	response := sessionJobRequest(t, http.MethodGet,
		sessionPath+"/jobs?limit=50", nil, sessionID)
	requireAPIStatus(t, response, http.StatusOK)

	for _, job := range decodeResponse[api.JobPage](t, response).Jobs {
		if job.JobId == jobID {
			return job
		}
	}

	require.Failf(t, "job not listed", "job %s", jobID)

	return api.Job{}
}

// A job the agent started in the background can be read, signalled and
// audited through the REST API: its output lines, the stop that ends it, and
// a later request that finds nothing running and is only recorded.
func TestAPISignalsARunningJobAndReadsItsOutputAndHistory(t *testing.T) {
	workspace := openFreshWorkspace(t, jobSignalWorkspacePrefix, nil)
	connection := openSessionConnection(t, workspace.sessionID)

	t.Cleanup(integrationInfra.DisableScriptedToolTurn)
	integrationInfra.EnableScriptedToolTurn(testinfra.ScriptedToolTurn{
		UserMessage: jobSignalMessage,
		Calls: []testinfra.ScriptedToolCall{{
			Name: "runCommand",
			Arguments: map[string]any{
				"command":    jobSignalCommand,
				"purpose":    jobSignalPurpose,
				"background": true,
			},
		}},
		FinalAnswer: jobSignalFinalAnswer,
	})

	sendSessionMessage(t, connection, workspace.sessionID, jobSignalMessage)
	readFramesUntilTurnCompleted(t, connection)

	response := sessionJobRequest(t, http.MethodGet,
		sessionPath+"/jobs?limit=5&state=running", nil, workspace.sessionID)
	requireAPIStatus(t, response, http.StatusOK)

	jobs := decodeResponse[api.JobPage](t, response).Jobs
	require.Len(t, jobs, 1)

	job := jobs[0]
	assert.Equal(t, jobSignalCommand, job.Command)
	assert.Equal(t, api.JobStateRunning, job.State)

	outputPath := sessionPath + "/jobs/" + job.JobId.String() + "/output"

	eventually(t, func() bool {
		output := decodeResponse[api.JobOutput](t, sessionJobRequest(t,
			http.MethodGet, outputPath+"?stream=both&cursor=0&limit=100", nil,
			workspace.sessionID))

		for _, line := range output.Lines {
			if line.Content == jobSignalOutputLine {
				return true
			}
		}

		return false
	}, jobSignalWait, jobSignalPoll, "the job's output line was stored")

	signalPath := sessionPath + "/jobs/" + job.JobId.String() + "/signal"

	stopped := sessionJobRequest(t, http.MethodPost, signalPath,
		[]byte(`{"signal":"stop"}`), workspace.sessionID)
	requireAPIStatus(t, stopped, http.StatusAccepted)

	stop := decodeResponse[api.JobSignalResponse](t, stopped)
	assert.True(t, stop.Signalled)
	assert.Equal(t, job.JobId, stop.JobId)

	eventually(t, func() bool {
		return sessionJob(t, workspace.sessionID, job.JobId).State ==
			api.JobStateSignalled
	}, jobSignalWait, jobSignalPoll, "the stopped job ended as signalled")

	again := sessionJobRequest(t, http.MethodPost, signalPath,
		[]byte(`{"signal":"kill"}`), workspace.sessionID)
	requireAPIStatus(t, again, http.StatusAccepted)
	assert.False(t, decodeResponse[api.JobSignalResponse](t, again).Signalled,
		"a job that already ended has nothing left to signal")

	history := sessionJobRequest(t, http.MethodGet,
		sessionPath+"/jobs/"+job.JobId.String()+"/signals", nil,
		workspace.sessionID)
	requireAPIStatus(t, history, http.StatusOK)

	records := decodeResponse[api.JobSignalRecordPage](t, history).SignalRequests
	require.Len(t, records, 2)
	assert.Equal(t, api.JobSignalRecordSignal("stop"), records[0].Signal)
	assert.True(t, records[0].Accepted)
	assert.Equal(t, api.JobSignalRecordSignal("kill"), records[1].Signal)
	assert.False(t, records[1].Accepted)
}
