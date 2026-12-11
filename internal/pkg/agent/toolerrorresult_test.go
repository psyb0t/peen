package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type toolErrorResultInput struct{}

// A tool's own deadline is a result the model can react to, not the end of
// the turn, and it reaches the model without source locations.
func TestHostToolHandlerReturnsAToolDeadlineAsAnErrorResult(t *testing.T) {
	t.Parallel()

	handler := hostToolHandler(
		func(context.Context, toolErrorResultInput) (struct{}, error) {
			return struct{}{}, ctxerrors.Wrap(
				context.DeadlineExceeded, "run command",
			)
		},
	)

	result, err := handler(context.Background(), elelem.ToolInput{
		CallID:    "call_1",
		Arguments: json.RawMessage(`{}`),
	})

	require.NoError(t, err, "a tool deadline must not end the turn")
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content, "run command")
	assert.NotContains(t, result.Content, errorLocationMarker)
}

func TestHostToolHandlerEndsTheTurnWhenTheTurnContextIsDone(t *testing.T) {
	t.Parallel()

	handler := hostToolHandler(
		func(context.Context, toolErrorResultInput) (struct{}, error) {
			return struct{}{}, ctxerrors.Wrap(
				context.Canceled, "run command",
			)
		},
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := handler(ctx, elelem.ToolInput{
		CallID:    "call_1",
		Arguments: json.RawMessage(`{}`),
	})

	require.ErrorIs(t, err, context.Canceled)
}

func TestToolErrorMessageKeepsBracketsInsideTheMessage(t *testing.T) {
	t.Parallel()

	missing := ctxerrors.Wrap(
		commerr.ErrNotFound, "open /work/[id] draft/file.txt",
	)

	joined := ctxerrors.Join(
		ctxerrors.Wrap(commerr.ErrNotFound, "read first"),
		ctxerrors.Wrap(commerr.ErrConflict, "read second"),
	)

	testCases := []struct {
		name string
		err  error
		want []string
	}{
		{
			name: "bracketed path",
			err:  ctxerrors.Wrap(missing, "read the file"),
			want: []string{
				"read the file: open /work/[id] draft/file.txt: " +
					commerr.ErrNotFound.Error(),
			},
		},
		{
			name: "joined errors keep every message",
			err:  joined,
			want: []string{
				"read first", "read second",
				commerr.ErrNotFound.Error(), commerr.ErrConflict.Error(),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			message := toolErrorMessage(tc.err)

			for _, want := range tc.want {
				assert.Contains(t, message, want)
			}

			assert.NotRegexp(t, `:\d+ in `, message)
		})
	}
}
