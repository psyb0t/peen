package harness

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshotAgentReturnsACopyOfAllowedTools(t *testing.T) {
	t.Parallel()

	snapshot := testSnapshot()

	agent, err := snapshot.Agent(testAgentName)
	require.NoError(t, err)
	require.NotEmpty(t, agent.AllowedTools)

	agent.AllowedTools[0] = testChangedValue

	again, err := snapshot.Agent(testAgentName)
	require.NoError(t, err)
	assert.Equal(t, "readFile", again.AllowedTools[0])
}

func TestResolverIgnoresPlainFilesInASkillsDirectory(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	skillsDirectory := filepath.Join(
		fixture.configRoot, agentsDirectoryName, skillsDirectoryName,
	)
	writeFile(t, filepath.Join(skillsDirectory, "README.md"), "notes\n")
	writeFile(t, filepath.Join(skillsDirectory, ".DS_Store"), "x")
	fixture.writeSkillAt(
		t, filepath.Join(skillsDirectory, "real-skill"), "real-skill",
		"source", testSkillBody,
	)

	snapshot := resolveFixture(t, fixture)

	assert.Empty(t, snapshot.Warnings())

	_, err := snapshot.ActivateSkill("real-skill")
	require.NoError(t, err)
}

func TestResolverStillReportsABrokenSkillDirectory(t *testing.T) {
	t.Parallel()

	fixture := newResolverFixture(t)
	empty := filepath.Join(
		fixture.configRoot, agentsDirectoryName, skillsDirectoryName, "empty",
	)
	makeDirectory(t, empty)

	snapshot := resolveFixture(t, fixture)

	require.Len(t, snapshot.Warnings(), 1)
	assert.Contains(t, snapshot.Warnings()[0].Reason, "no SKILL.md")
}

func TestDiagnosticsKeepAngleBracketsAndAmpersandsReadable(t *testing.T) {
	t.Parallel()

	snapshot := testSnapshot()
	snapshot.warnings = []Warning{{
		Kind:   SourceKindRule,
		Source: "/app/a&b.md",
		Reason: "needs a < b and c > d",
	}}

	blocks, err := snapshot.PromptBlocks(testAgentName)
	require.NoError(t, err)

	var diagnostics string

	for _, block := range blocks {
		if strings.HasPrefix(block.Content, "<diagnostics>") {
			diagnostics = block.Content
		}
	}

	require.NotEmpty(t, diagnostics)
	assert.Contains(t, diagnostics, "a < b and c > d")
	assert.Contains(t, diagnostics, "/app/a&b.md")
	assert.NotContains(t, diagnostics, "\\u003c")
	assert.NotContains(t, diagnostics, "\\u0026")
}
