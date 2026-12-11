package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/mcptools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An mcp.json that appeared after the worker started has not been loaded yet.
// The first message that uses one of its prompts must load it before it looks
// for the server.
func TestExpandMCPPromptRefreshesServersBeforeLookingForTheServer(
	t *testing.T,
) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), mcpFeatureFile)
	require.NoError(t, os.WriteFile(path, []byte(mcpFeatureScript), 0o600))

	notes := mcptools.Server{
		Name: mcpFeatureServer, Source: mcptools.SourceConfig,
		Transport: mcptools.TransportStdio,
		Command:   "bash", Args: []string{path},
		Instructions: true, Resources: true, Prompts: true,
	}

	manager := mcptools.New(mcptools.Options{
		BaseEnvironment:      os.Environ(),
		StartTimeout:         30 * time.Second,
		MaxInstructionsBytes: 4096,
		Reload: func() ([]mcptools.Server, []mcptools.Status) {
			return []mcptools.Server{notes}, nil
		},
	})
	t.Cleanup(func() { assert.NoError(t, manager.Close()) })

	runtime := &Runtime{mcp: manager, maxMessageBytes: 1 << 20}

	expanded, err := runtime.expandMCPPrompt(t.Context(), TurnRequest{
		Message: "/mcp:notes:review focus=tests",
	})
	require.NoError(t, err)

	assert.Contains(t, expanded.Message, `<mcpPrompt server="notes"`)
}
