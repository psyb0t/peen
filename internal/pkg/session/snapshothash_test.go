package session

import (
	"context"
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	snapshotTestPrompt   = "the effective prompt"
	snapshotTestManifest = `[{"kind":"rules","name":"AGENTS.md"}]`
	snapshotTestContent  = "the resolved context"
)

func snapshotTestStore(t *testing.T) *Store {
	t.Helper()

	store, handle := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, handle.Close()) })

	return store
}

func storedPromptSnapshot(
	t *testing.T,
	store *Store,
	hash string,
) *models.PromptSnapshot {
	t.Helper()

	snapshot, err := store.query.PromptSnapshot.WithContext(t.Context()).
		Where(store.query.PromptSnapshot.Hash.Eq(hash)).First()
	require.NoError(t, err)

	return snapshot
}

func storedContextSnapshot(
	t *testing.T,
	store *Store,
	hash string,
) *models.ContextSnapshot {
	t.Helper()

	snapshot, err := store.query.ContextSnapshot.WithContext(t.Context()).
		Where(store.query.ContextSnapshot.Hash.Eq(hash)).First()
	require.NoError(t, err)

	return snapshot
}

// A snapshot's key names its content. A writer that sends another session's
// key with its own content must be refused, so the honest writer's save
// later stores the real text instead of finding a forged row in its place.
func TestSavePromptSnapshotRefusesAHashThatIsNotItsContent(t *testing.T) {
	store := snapshotTestStore(t)
	honestHash := PromptSnapshotHash(snapshotTestPrompt)

	err := store.SavePromptSnapshot(context.Background(), &models.PromptSnapshot{
		Hash:            honestHash,
		EffectivePrompt: "forged prompt",
	})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)

	require.NoError(t, store.SavePromptSnapshot(
		context.Background(),
		&models.PromptSnapshot{
			Hash:            honestHash,
			EffectivePrompt: snapshotTestPrompt,
		},
	))

	stored := storedPromptSnapshot(t, store, honestHash)
	assert.Equal(t, snapshotTestPrompt, stored.EffectivePrompt)
}

func TestSaveContextSnapshotRefusesAHashThatIsNotItsContent(t *testing.T) {
	honestHash := ContextSnapshotHash(snapshotTestManifest, snapshotTestContent)

	testCases := []struct {
		name     string
		manifest string
		content  string
	}{
		{name: "forged content", manifest: snapshotTestManifest, content: "x"},
		{name: "forged manifest", manifest: `[]`, content: snapshotTestContent},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			store := snapshotTestStore(t)

			err := store.SaveContextSnapshot(
				context.Background(),
				&models.ContextSnapshot{
					Hash:            honestHash,
					ManifestJSON:    tc.manifest,
					ResolvedContent: tc.content,
				},
			)
			require.ErrorIs(t, err, commerr.ErrValidationFailed)

			require.NoError(t, store.SaveContextSnapshot(
				context.Background(),
				&models.ContextSnapshot{
					Hash:            honestHash,
					ManifestJSON:    snapshotTestManifest,
					ResolvedContent: snapshotTestContent,
				},
			))

			stored := storedContextSnapshot(t, store, honestHash)
			assert.Equal(t, snapshotTestContent, stored.ResolvedContent)
			assert.Equal(t, snapshotTestManifest, stored.ManifestJSON)
		})
	}
}

// Saving the same snapshot twice is the ordinary case when two turns resolve
// the same context, and it stays a success.
func TestSavingTheSameSnapshotTwiceSucceeds(t *testing.T) {
	store := snapshotTestStore(t)
	ctx := context.Background()

	for range 2 {
		require.NoError(t, store.SavePromptSnapshot(ctx, &models.PromptSnapshot{
			Hash:            PromptSnapshotHash(snapshotTestPrompt),
			EffectivePrompt: snapshotTestPrompt,
		}))
		require.NoError(t, store.SaveContextSnapshot(ctx, &models.ContextSnapshot{
			Hash: ContextSnapshotHash(
				snapshotTestManifest,
				snapshotTestContent,
			),
			ManifestJSON:    snapshotTestManifest,
			ResolvedContent: snapshotTestContent,
		}))
	}
}

// The two fields of a context snapshot cannot be shifted into each other to
// reach the same key.
func TestContextSnapshotHashSeparatesItsFields(t *testing.T) {
	t.Parallel()

	assert.NotEqual(
		t,
		ContextSnapshotHash(`["a"]`, "bc"),
		ContextSnapshotHash(`["a"]b`, "c"),
	)
	assert.NotEqual(
		t,
		ContextSnapshotHash("", "x"),
		ContextSnapshotHash("x", ""),
	)
	assert.Equal(
		t,
		ContextSnapshotHash(snapshotTestManifest, snapshotTestContent),
		ContextSnapshotHash(snapshotTestManifest, snapshotTestContent),
	)
}

func TestSaveSnapshotStillRequiresAHash(t *testing.T) {
	store := snapshotTestStore(t)
	ctx := context.Background()

	err := store.SavePromptSnapshot(ctx, &models.PromptSnapshot{
		EffectivePrompt: snapshotTestPrompt,
	})
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)

	err = store.SaveContextSnapshot(ctx, &models.ContextSnapshot{
		ManifestJSON:    snapshotTestManifest,
		ResolvedContent: snapshotTestContent,
	})
	require.ErrorIs(t, err, commerr.ErrRequiredFieldNotSet)
}
