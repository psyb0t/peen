package main

import (
	"os"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/control"
	"github.com/psyb0t/peen/internal/pkg/worker/supervisor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestControllerShutdownCoversWorkerStopAndDrain(t *testing.T) {
	t.Parallel()

	// Workers stop concurrently, so the slowest single graceful stop, the
	// dependent drain before it, and closing the database must all fit.
	assert.Greater(t, controllerShutdownTimeout,
		supervisor.DefaultStopTimeout+control.DependentDrainTimeout)
}

func TestRunnerShutdownDefaultAppliesOnlyWhenUnset(t *testing.T) {
	testCases := []struct {
		name  string
		set   bool
		value string
		want  string
	}{
		{name: "unset", want: controllerShutdownTimeout.String()},
		{name: "operator value", set: true, value: "90s", want: "90s"},
		{name: "operator empty value", set: true, value: "", want: ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(runnerShutdownTimeoutEnv, tc.value)
			if !tc.set {
				require.NoError(t, os.Unsetenv(runnerShutdownTimeoutEnv))
			}

			applyRunnerShutdownDefault()

			got, found := os.LookupEnv(runnerShutdownTimeoutEnv)
			assert.True(t, found)
			assert.Equal(t, tc.want, got)

			if tc.want == "" {
				return
			}

			parsed, err := time.ParseDuration(got)
			require.NoError(t, err)
			assert.Positive(t, parsed)
		})
	}
}
