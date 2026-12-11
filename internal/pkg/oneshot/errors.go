package oneshot

import "errors"

// ErrQuestionUnanswerable reports that the agent asked a question that got no
// answer, so the run cancelled the turn. No terminal was attached, or the
// user gave an empty answer, or the input ended or failed.
var ErrQuestionUnanswerable = errors.New(
	"the agent asked a question that was not answered",
)
