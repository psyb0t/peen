package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsTerminalRejectsCharacterDevicesThatAreNotTerminals(t *testing.T) {
	t.Parallel()

	devNull, err := os.Open(os.DevNull)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, devNull.Close()) })

	assert.False(t, isTerminal(devNull))

	regular, err := os.Create(filepath.Join(t.TempDir(), "input"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, regular.Close()) })

	assert.False(t, isTerminal(regular))

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, reader.Close())
		require.NoError(t, writer.Close())
	})

	assert.False(t, isTerminal(reader))
}

func TestRoutesLogsToStderrEarlyForEveryCommandThatWritesFrames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "no arguments", args: []string{"peen"}},
		{name: "exec", args: []string{"peen", execCommandName, "prompt"}, want: true},
		{name: "system", args: []string{"peen", systemCommandName, "prompt"}, want: true},
		{name: "session", args: []string{"peen", "session", "list"}},
		{name: "run", args: []string{"peen", "run"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.want, routesLogsToStderrEarly(test.args))
		})
	}
}
