package config

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func retentionSettingKeys() []string {
	return []string{
		"PEEN_EXECUTION_RETENTION",
		"PEEN_RETENTION_INTERVAL",
		"PEEN_VACUUM_ON_START",
	}
}

// parseWithRetentionEnvironment sets the minimum environment Parse needs and
// returns what it reads.
func parseWithRetentionEnvironment(t *testing.T) (Config, error) {
	t.Helper()

	t.Chdir(t.TempDir())
	t.Setenv("PEEN_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("PEEN_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	t.Setenv("PEEN_UPSTREAMS", `[{"name":"aigate","type":"openai"}]`)
	t.Setenv("PEEN_DEFAULT_MODEL", testQualifiedModel)
	t.Setenv("PEEN_MAX_CONTEXT_TOKENS", "8192")
	t.Setenv("PEEN_OUTPUT_RESERVE_TOKENS", "2048")

	return Parse()
}

func TestRetentionSettingsDefault(t *testing.T) {
	config, err := parseWithRetentionEnvironment(t)

	require.NoError(t, err)
	assert.Equal(t, 720*time.Hour, config.ExecutionRetention)
	assert.Equal(t, time.Hour, config.RetentionInterval)
	assert.False(t, config.VacuumOnStart)
}

func TestRetentionSettingsAreRead(t *testing.T) {
	t.Setenv("PEEN_EXECUTION_RETENTION", "36h")
	t.Setenv("PEEN_RETENTION_INTERVAL", "15m")
	t.Setenv("PEEN_VACUUM_ON_START", "true")

	config, err := parseWithRetentionEnvironment(t)

	require.NoError(t, err)
	assert.Equal(t, 36*time.Hour, config.ExecutionRetention)
	assert.Equal(t, 15*time.Minute, config.RetentionInterval)
	assert.True(t, config.VacuumOnStart)
}

func TestZeroExecutionRetentionKeepsEveryExecution(t *testing.T) {
	t.Setenv("PEEN_EXECUTION_RETENTION", "0")

	config, err := parseWithRetentionEnvironment(t)

	require.NoError(t, err)
	assert.Zero(t, config.ExecutionRetention)
}

func TestInvalidRetentionSettingsStopStartup(t *testing.T) {
	testCases := []struct {
		name  string
		key   string
		value string
		// namesKey is set when startup names the setting it refused.
		namesKey bool
	}{
		{"negative retention", "PEEN_EXECUTION_RETENTION", "-1h", true},
		{"zero interval", "PEEN_RETENTION_INTERVAL", "0", true},
		{"negative interval", "PEEN_RETENTION_INTERVAL", "-5m", true},
		{"unparsable retention", "PEEN_EXECUTION_RETENTION", "soon", false},
		{"unparsable interval", "PEEN_RETENTION_INTERVAL", "often", false},
		{"unparsable vacuum flag", "PEEN_VACUUM_ON_START", "maybe", false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)

			_, err := parseWithRetentionEnvironment(t)

			require.Error(t, err)

			if tc.namesKey {
				assert.Contains(t, err.Error(), tc.key)
			}
		})
	}
}

func TestValidateRefusesBadRetentionValues(t *testing.T) {
	t.Parallel()

	config := testConfig(t)
	config.ExecutionRetention = -time.Second
	require.ErrorIs(t, config.Validate(), ErrInvalidConfig)

	config = testConfig(t)
	config.RetentionInterval = 0
	require.ErrorIs(t, config.Validate(), ErrInvalidConfig)

	config = testConfig(t)
	config.ExecutionRetention = 0
	require.NoError(t, config.Validate())
}

func TestRetentionSettingsStayOutOfTheWorkerEnvironment(t *testing.T) {
	for _, key := range retentionSettingKeys() {
		t.Setenv(key, "1h")
	}

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	controlEnvironment := ControlWorkerEnvironment(
		[]string{
			"PEEN_EXECUTION_RETENTION=1h",
			"PEEN_RETENTION_INTERVAL=1h",
			"PEEN_VACUUM_ON_START=true",
		},
		nil,
	)

	for _, key := range retentionSettingKeys() {
		assert.NotContains(t, environment, key)
		assert.True(t, workerEnvironmentReserved(key), key)
		assert.False(t, workerRuntimeEnvironmentKey(key), key)
		assert.NotContains(t, controlEnvironment, key+"=1h")
		assert.NotContains(t, controlEnvironment, key+"=true")
	}
}
