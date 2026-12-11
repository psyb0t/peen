package agent

import (
	"fmt"
	"slices"
	"testing"

	"github.com/psyb0t/elelem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithoutHistoryCarriesTheEarlierNoticeCounts(t *testing.T) {
	t.Parallel()

	messages := slices.Concat(
		[]elelem.Message{fitTestUser("first request")},
		fitTestRound("a", "readFile", `{"path":"/one"}`, "one"),
		fitTestRound("b", "listFiles", `{"path":"/two"}`, "two"),
		[]elelem.Message{fitTestUser("second request")},
	)

	first := withoutHistory(messages, []historyRange{{start: 1, end: 3}})
	require.Len(t, first, 5)

	notice, found := fitTestNotice(first)
	require.True(t, found)
	assert.Equal(t,
		droppedHistoryNotice(1, 0, []string{`readFile {"path":"/one"}`}),
		notice)

	// The notice sits at index 1, the second round at 2 and 3.
	second := withoutHistory(first, []historyRange{{start: 2, end: 4}})

	notice, found = fitTestNotice(second)
	require.True(t, found)
	assert.Equal(t,
		droppedHistoryNotice(2, 0, []string{
			`readFile {"path":"/one"}`,
			`listFiles {"path":"/two"}`,
		}),
		notice)

	count := 0

	for _, text := range fitTestTexts(second) {
		if len(text) >= len(droppedHistoryLead) &&
			text[:len(droppedHistoryLead)] == droppedHistoryLead {
			count++
		}
	}

	assert.Equal(t, 1, count, "one notice replaces the earlier one")
}

func TestWithoutHistoryCarriesAMoreCountPastTheCallLimit(t *testing.T) {
	t.Parallel()

	rounds := droppedNoticeCallLimit + 2
	messages := make([]elelem.Message, 0, 2*rounds+2)
	messages = append(messages, fitTestUser("request"))

	for index := range rounds {
		messages = append(messages, fitTestRound(
			fmt.Sprint(index), "readFile", `{"path":"/f"}`, "x")...)
	}

	messages = append(messages, fitTestUser("again"))
	end := 1 + 2*rounds

	first := withoutHistory(messages, []historyRange{{start: 1, end: end}})
	second := withoutHistory(
		append(first, fitTestRound("z", "readFile", `{"path":"/f"}`, "x")...),
		[]historyRange{{start: len(first), end: len(first) + 2}},
	)

	notice, found := fitTestNotice(second)
	require.True(t, found)
	assert.Contains(t, notice, fmt.Sprintf("%d of the model's earlier replies",
		droppedNoticeCallLimit+3))
	assert.Contains(t, notice, "and 3 more")
}
