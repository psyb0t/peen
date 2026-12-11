package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testWorkerProviderKey             = "PEEN_TEST_WORKER_PROVIDER_KEY"
	envCompactionTargetPercentForTest = "PEEN_COMPACTION_TARGET_PERCENT"

	// retiredFieldPrefixForTest marks a setting Config reads only to refuse
	// it with a pointer to its replacement.
	retiredFieldPrefixForTest = "Retired"
)

func TestWorkerEnvironmentCarriesRuntimeAndProviderConfiguration(t *testing.T) {
	t.Setenv("PEEN_DEFAULT_MODEL", testQualifiedModel)
	t.Setenv("PEEN_TOOL_MAX_EDITS", "17")
	t.Setenv(testWorkerProviderKey, "test-provider-credential")
	t.Setenv("PEEN_STATE_DIR", "/controller/state")
	t.Setenv("PEEN_API_TOKEN", "controller-api-token")
	t.Setenv("PEEN_DOCKER_SOCKET", "/var/run/docker.sock")
	t.Setenv("PEEN_WORKER_UID", "0")

	config := testConfig(t)
	config.UpstreamsJSON = `[{"name":"aigate","type":"openai","apiKeyEnv":"` +
		testWorkerProviderKey + `"}]`

	environment, err := config.WorkerEnvironment()
	require.NoError(t, err)

	assert.Equal(t, testQualifiedModel, environment["PEEN_DEFAULT_MODEL"])
	assert.Equal(t, "17", environment["PEEN_TOOL_MAX_EDITS"])
	assert.Equal(
		t,
		"test-provider-credential",
		environment[testWorkerProviderKey],
	)
	assert.NotContains(t, environment, "PEEN_STATE_DIR")
	assert.NotContains(t, environment, "PEEN_API_TOKEN")
	assert.NotContains(t, environment, "PEEN_DOCKER_SOCKET")
	assert.NotContains(t, environment, "PEEN_WORKER_UID")
}

// The ask tool runs in the worker, so the worker has to see the bound.
func TestWorkerEnvironmentCarriesTheAskTimeout(t *testing.T) {
	t.Setenv("PEEN_ASK_TIMEOUT", "20m")

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	assert.Equal(t, "20m", environment["PEEN_ASK_TIMEOUT"])
}

// The worker settles a tool call a crash cut off only when the controller
// resumes work after a crash, so the worker has to see the mode.
func TestWorkerEnvironmentCarriesTheCrashRecoveryMode(t *testing.T) {
	t.Setenv("PEEN_CRASH_RECOVERY", string(CrashRecoveryResume))

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	assert.Equal(t, string(CrashRecoveryResume),
		environment["PEEN_CRASH_RECOVERY"])
}

func TestWorkerEnvironmentCarriesDisabledCoreSettings(t *testing.T) {
	t.Setenv("PEEN_AGENT", "reviewer")
	t.Setenv("PEEN_DISABLED_CORE_SKILLS", "planning")
	t.Setenv("PEEN_DISABLED_CORE_AGENTS", "all")

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	assert.Equal(t, "reviewer", environment["PEEN_AGENT"])
	assert.Equal(t, "planning", environment["PEEN_DISABLED_CORE_SKILLS"])
	assert.Equal(t, "all", environment["PEEN_DISABLED_CORE_AGENTS"])
}

// A worker resolves its own harness and system prompt, so it has to see every
// switch that removes built-in text, or its prompt differs from the
// controller's.
func TestWorkerEnvironmentCarriesBlankAgentSettings(t *testing.T) {
	t.Setenv("PEEN_DISABLE_CORE_INSTRUCTIONS", "true")
	t.Setenv("PEEN_DISABLE_BASE_SYSTEM_PROMPT", "true")
	t.Setenv("PEEN_BLANK_AGENT", "true")

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	for _, key := range []string{
		"PEEN_DISABLE_CORE_INSTRUCTIONS",
		"PEEN_DISABLE_BASE_SYSTEM_PROMPT",
		"PEEN_BLANK_AGENT",
	} {
		assert.Equal(t, "true", environment[key], key)
	}
}

func TestWorkerEnvironmentDoesNotForwardAuditLogSettings(t *testing.T) {
	t.Setenv("PEEN_LOG_RETENTION", "48h")
	t.Setenv("PEEN_LOG_DIRECTORY", "/controller/logs")

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	assert.NotContains(t, environment, "PEEN_LOG_RETENTION")
	assert.NotContains(t, environment, "PEEN_LOG_DIRECTORY")
}

func TestWorkerEnvironmentRefusesAReservedProviderCredentialKey(t *testing.T) {
	t.Setenv("PEEN_STATE_DIR", "/controller/state")

	config := testConfig(t)
	config.UpstreamsJSON = `[{"name":"aigate","type":"openai","apiKeyEnv":"PEEN_STATE_DIR"}]`

	_, err := config.WorkerEnvironment()

	require.ErrorIs(t, err, ErrInvalidConfig)
}

func TestWorkerEnvironmentReservesAuditLogRetentionKeys(t *testing.T) {
	for _, key := range []string{
		"PEEN_LOG_RETENTION",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "present")

			config := testConfig(t)
			config.UpstreamsJSON = `[{"name":"aigate","type":"openai","apiKeyEnv":"` +
				key + `"}]`

			_, err := config.WorkerEnvironment()

			require.ErrorIs(t, err, ErrInvalidConfig)
		})
	}
}

func TestControlWorkerEnvironment(t *testing.T) {
	t.Parallel()

	credentialKeys := []string{testWorkerProviderKey, "PEEN_API_TOKEN"}

	testCases := []struct {
		name     string
		entry    string
		wantKept bool
	}{
		{name: "api token", entry: "PEEN_API_TOKEN=token"},
		{name: "state directory", entry: "PEEN_STATE_DIR=/state"},
		{name: "config directory", entry: "PEEN_CONFIG_DIR=/config"},
		{name: "docker socket", entry: "PEEN_DOCKER_SOCKET=/docker.sock"},
		{name: "docker host", entry: "DOCKER_HOST=unix:///docker.sock"},
		{name: "listen address", entry: "PEEN_HTTP_LISTEN_ADDRESS=127.0.0.1:1"},
		{name: "host identity", entry: "PEEN_HOST_USERNAME=someone"},
		{name: "log directory", entry: "PEEN_LOG_DIRECTORY=/logs"},
		{name: "worker bootstrap", entry: "PEEN_WORKER_UID=0"},
		{name: "unlisted setting", entry: "PEEN_NOT_A_WORKER_KEY=value"},
		{
			name:     "allowlisted setting",
			entry:    "PEEN_DEFAULT_MODEL=" + testQualifiedModel,
			wantKept: true,
		},
		{
			name:     "provider credential",
			entry:    testWorkerProviderKey + "=credential",
			wantKept: true,
		},
		{name: "ordinary variable", entry: "PATH=/usr/bin", wantKept: true},
		{name: "log level", entry: "LOG_LEVEL=debug", wantKept: true},
		{name: "log format is replaced", entry: "LOG_FORMAT=text"},
	}

	// The controller relays a control worker's output, so the worker always
	// writes JSON whatever the controller's own format is.
	jsonFormat := "LOG_FORMAT=json"

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := ControlWorkerEnvironment(
				[]string{tc.entry},
				credentialKeys,
			)

			if tc.wantKept {
				assert.Equal(t, []string{tc.entry, jsonFormat}, got)

				return
			}

			assert.Equal(t, []string{jsonFormat}, got)
		})
	}
}

func TestWorkerEnvironmentCarriesLogSettingsAsJSON(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_ADD_SOURCE", "true")
	t.Setenv("LOG_FORMAT", "text")

	environment, err := testConfig(t).WorkerEnvironment()
	require.NoError(t, err)

	assert.Equal(t, "debug", environment["LOG_LEVEL"])
	assert.Equal(t, "true", environment["LOG_ADD_SOURCE"])
	assert.Equal(t, "json", environment["LOG_FORMAT"])
}

func TestConfigValidateDockerHostIdentity(t *testing.T) {
	base := testConfig(t)

	testCases := []struct {
		name     string
		username string
		home     string
		wantErr  bool
	}{
		{
			name: "both omitted for a host controller",
		},
		{
			name:     "complete Docker controller identity",
			username: "developer",
			home:     "/home/developer",
		},
		{
			name:     "username without home",
			username: "developer",
			wantErr:  true,
		},
		{
			name:    "home without username",
			home:    "/home/developer",
			wantErr: true,
		},
		{
			name:     "relative home",
			username: "developer",
			home:     "home/developer",
			wantErr:  true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := base
			config.HostUsername = tc.username
			config.HostHome = tc.home

			err := config.Validate()
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidConfig)

				return
			}

			require.NoError(t, err)
		})
	}
}

// The compaction target is read by the worker, which runs compaction, so both
// worker kinds must receive it. Zero turns the target off and must cross too.
func TestWorkerEnvironmentCarriesTheCompactionTarget(t *testing.T) {
	const key = envCompactionTargetPercentForTest

	for _, value := range []string{"0", "75"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(key, value)

			environment, err := testConfig(t).WorkerEnvironment()
			require.NoError(t, err)
			assert.Equal(t, value, environment[key])

			entry := key + "=" + value
			kept := ControlWorkerEnvironment([]string{entry}, nil)
			assert.Contains(t, kept, entry)
		})
	}
}

// Every setting is either passed to workers or kept by the controller. A key
// in neither list is dropped from both worker kinds, so a worker silently runs
// with the default whatever the operator set.
func TestEverySettingIsForwardedToWorkersOrReserved(t *testing.T) {
	t.Parallel()

	configType := reflect.TypeFor[Config]()

	for field := range configType.Fields() {
		if strings.HasPrefix(field.Name, retiredFieldPrefixForTest) {
			continue
		}

		key, _, _ := strings.Cut(field.Tag.Get("env"), ",")
		if key == "" {
			continue
		}

		forwarded := workerRuntimeEnvironmentKey(key)
		reserved := workerEnvironmentReserved(key)

		assert.True(
			t,
			forwarded || reserved,
			"%s is neither forwarded to workers nor reserved",
			key,
		)
		assert.False(
			t,
			forwarded && reserved,
			"%s is both forwarded to workers and reserved",
			key,
		)
	}
}
