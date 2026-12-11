package session

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	workerTestKind       = "docker"
	workerTestSpace      = "default"
	workerTestState      = "starting"
	workerTestLaunchHash = "launch-hash"
	workerTestProcessID  = 4242
	workerTestContainer  = "container-id"
	workerTestDigest     = "sha256:0123456789abcdef"
	workerTestExitCode   = 137
)

func createWorkerForTest(
	ctx context.Context,
	t *testing.T,
	store *Store,
	sessionID uuid.UUID,
) uuid.UUID {
	t.Helper()

	generation, err := store.CreateWorkerGeneration(ctx, sessionID,
		CreateWorkerGenerationInput{
			ID: uuid.New(), Kind: workerTestKind, AgentSpace: workerTestSpace,
			State: workerTestState, Workspace: testWorkspace,
			SocketPath:     "/run/worker.sock",
			CredentialHash: workerTestLaunchHash,
		})
	require.NoError(t, err)

	return generation.ID
}

func TestRecordWorkerWritersStoreTheirColumnsOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	session := newTestSession(ctx, t, store)
	generationID := createWorkerForTest(ctx, t, store, session.ID)
	other := createWorkerForTest(ctx, t, store, session.ID)

	require.NoError(t, store.RecordWorkerProcess(ctx, generationID,
		workerTestProcessID))

	stored, err := store.GetWorkerGeneration(ctx, session.ID, generationID)
	require.NoError(t, err)
	assert.Equal(t, workerTestProcessID, stored.ProcessID)
	assert.Empty(t, stored.ContainerID)
	assert.Zero(t, stored.ExitCode)

	require.NoError(t, store.RecordWorkerContainer(ctx, generationID,
		workerTestContainer, workerTestDigest))

	stored, err = store.GetWorkerGeneration(ctx, session.ID, generationID)
	require.NoError(t, err)
	assert.Equal(t, workerTestContainer, stored.ContainerID)
	assert.Equal(t, workerTestDigest, stored.ImageDigest)
	assert.Equal(t, workerTestProcessID, stored.ProcessID)

	require.NoError(t, store.RecordWorkerExit(ctx, generationID,
		workerTestExitCode))

	stored, err = store.GetWorkerGeneration(ctx, session.ID, generationID)
	require.NoError(t, err)
	assert.Equal(t, workerTestExitCode, stored.ExitCode)
	assert.Equal(t, workerTestContainer, stored.ContainerID)
	assert.Equal(t, workerTestState, stored.State)
	assert.Equal(t, workerTestLaunchHash, stored.CredentialHash)

	untouched, err := store.GetWorkerGeneration(ctx, session.ID, other)
	require.NoError(t, err)
	assert.Zero(t, untouched.ProcessID)
	assert.Empty(t, untouched.ContainerID)
	assert.Zero(t, untouched.ExitCode)
}

func TestRecordWorkerWritersRefuseAnUnknownGeneration(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	unknown := uuid.New()

	require.ErrorIs(t,
		store.RecordWorkerProcess(ctx, unknown, workerTestProcessID),
		commerr.ErrNotFound)
	require.ErrorIs(t,
		store.RecordWorkerContainer(ctx, unknown, workerTestContainer,
			workerTestDigest),
		commerr.ErrNotFound)
	require.ErrorIs(t,
		store.RecordWorkerExit(ctx, unknown, workerTestExitCode),
		commerr.ErrNotFound)
}
