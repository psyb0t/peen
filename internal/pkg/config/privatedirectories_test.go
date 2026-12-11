package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/psyb0t/peen/internal/pkg/config"
	"github.com/stretchr/testify/require"
)

const privateTestDirectoryMode = 0o700

// A worker socket root is validated at startup: it must be absolute, and it
// may not put every session's socket directory inside the directory a Docker
// worker receives.
func TestConfigRefusesAWorkerSocketRootThatIsRelativeOrInsideConfig(
	t *testing.T,
) {
	t.Parallel()

	testCases := []struct {
		name      string
		sockets   string
		wantValid bool
	}{
		{name: "separate absolute directory", sockets: "/run/peen/workers", wantValid: true},
		{name: "default under the state directory", wantValid: true},
		{name: "relative", sockets: "workers"},
		{name: "the config directory", sockets: stateTestConfigDirectory},
		{
			name:    "inside the config directory",
			sockets: filepath.Join(stateTestConfigDirectory, "sockets"),
		},
		{name: "containing the config directory", sockets: "/srv/peen"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			deployment := stateTestConfig()
			deployment.WorkerSocketDirectory = tc.sockets

			err := deployment.Validate()
			if tc.wantValid {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, config.ErrInvalidConfig)
		})
	}
}

func TestConfigRefusesASymlinkedSocketRootInsideConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	configDirectory := filepath.Join(root, "config")
	stateDirectory := filepath.Join(root, "state")
	require.NoError(t, os.MkdirAll(filepath.Join(configDirectory, "inner"), privateTestDirectoryMode))
	require.NoError(t, os.MkdirAll(stateDirectory, privateTestDirectoryMode))

	link := filepath.Join(root, "sockets")
	require.NoError(t, os.Symlink(filepath.Join(configDirectory, "inner"), link))

	deployment := stateTestConfig()
	deployment.ConfigDirectory = configDirectory
	deployment.StateDirectory = stateDirectory
	deployment.WorkerSocketDirectory = link

	require.ErrorIs(t, deployment.Validate(), config.ErrInvalidConfig)
}

// The learned directory is compared with the private directories after their
// symlinks resolve, as the state and config separation check does.
func TestConfigRefusesASymlinkedLearnedDirectoryIntoPrivateDirectories(
	t *testing.T,
) {
	t.Parallel()

	testCases := []struct {
		name   string
		target func(config, state string) string
	}{
		{
			name:   "into the state directory",
			target: func(_, state string) string { return state },
		},
		{
			name:   "to the config directory",
			target: func(config, _ string) string { return config },
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			configDirectory := filepath.Join(root, "config")
			stateDirectory := filepath.Join(root, "state")
			require.NoError(t, os.MkdirAll(configDirectory, privateTestDirectoryMode))
			require.NoError(t, os.MkdirAll(stateDirectory, privateTestDirectoryMode))

			link := filepath.Join(root, "learned")
			require.NoError(t, os.Symlink(
				tc.target(configDirectory, stateDirectory), link,
			))

			deployment := stateTestConfig()
			deployment.ConfigDirectory = configDirectory
			deployment.StateDirectory = stateDirectory
			deployment.AutoEvolve = true
			deployment.LearnedDirectory = link

			require.ErrorIs(t, deployment.Validate(), config.ErrInvalidConfig)
		})
	}
}

func TestConfigAcceptsALearnedDirectoryOutsideThePrivateDirectories(
	t *testing.T,
) {
	t.Parallel()

	root := t.TempDir()
	configDirectory := filepath.Join(root, "config")
	stateDirectory := filepath.Join(root, "state")
	learnedDirectory := filepath.Join(root, "learned")
	require.NoError(t, os.MkdirAll(configDirectory, privateTestDirectoryMode))
	require.NoError(t, os.MkdirAll(stateDirectory, privateTestDirectoryMode))
	require.NoError(t, os.MkdirAll(learnedDirectory, privateTestDirectoryMode))

	deployment := stateTestConfig()
	deployment.ConfigDirectory = configDirectory
	deployment.StateDirectory = stateDirectory
	deployment.AutoEvolve = true
	deployment.LearnedDirectory = learnedDirectory

	require.NoError(t, deployment.Validate())
}
