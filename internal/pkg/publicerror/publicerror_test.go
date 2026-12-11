package publicerror

import (
	"errors"
	"testing"

	"github.com/psyb0t/ctxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errBase            = errors.New("base failure")
	errOther           = errors.New("other failure")
	errBracketedChoice = errors.New("pick one of [a b]")
)

func TestMessage(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "plain error", err: errBase, want: "base failure"},
		{
			name: "wrapped once",
			err:  ctxerrors.Wrap(errBase, "load skill"),
			want: "load skill: base failure",
		},
		{
			name: "wrapped twice",
			err: ctxerrors.Wrap(
				ctxerrors.Wrap(errBase, "load skill"),
				"resolve harness",
			),
			want: "resolve harness: load skill: base failure",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			message := Message(tc.err)

			assert.Equal(t, tc.want, message)
			assert.NotContains(t, message, ".go:")
		})
	}
}

func TestTextStripsARenderedErrorLikeMessage(t *testing.T) {
	t.Parallel()

	rendered := ctxerrors.Wrap(errBase, "run turn workflow").Error()

	text := Text(rendered)

	assert.Equal(t, "run turn workflow: base failure", text)
	assert.NotContains(t, text, ".go:")
	assert.Equal(t, "already plain", Text("  already plain "))
}

func TestTextKeepsEveryMemberOfAJoinedError(t *testing.T) {
	t.Parallel()

	joined := errors.Join(
		ctxerrors.Wrap(errBase, "first step"),
		ctxerrors.Wrap(errOther, "second step"),
	)

	message := Message(joined)

	assert.Equal(
		t,
		"first step: base failure\nsecond step: other failure",
		message,
	)
	assert.NotContains(t, message, ".go:")
}

func TestTextKeepsABracketThatIsNotALocation(t *testing.T) {
	t.Parallel()

	err := ctxerrors.Wrap(errBracketedChoice, "validate choice")

	message := Message(err)

	assert.Equal(t, "validate choice: pick one of [a b]", message)
	assert.NotContains(t, message, ".go:")
}

func TestPublicMessageWinsOverTheChain(t *testing.T) {
	t.Parallel()

	public := WithMessage("limit reached", errBase)

	assert.Equal(t, "limit reached", Message(public))
	assert.Equal(
		t,
		"limit reached",
		Message(ctxerrors.Wrap(public, "run turn")),
	)
}

func TestWithMessageStillMatchesItsCause(t *testing.T) {
	t.Parallel()

	public := WithMessage("limit reached", errBase)

	require.ErrorIs(t, public, errBase)
	require.ErrorIs(t, ctxerrors.Wrap(public, "run turn"), errBase)

	var found Public

	require.ErrorAs(t, ctxerrors.Wrap(public, "run turn"), &found)
	assert.Equal(t, "limit reached", found.PublicMessage())
	assert.Equal(t, "limit reached", public.Error())
}
