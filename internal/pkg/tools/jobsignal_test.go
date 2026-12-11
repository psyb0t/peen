package tools

import (
	"context"

	"github.com/google/uuid"
)

// Signal is SignalContext without the persistence error, for tests that only
// look at the job's state after the request.
func (r *JobRegistry) Signal(
	ctx context.Context,
	id uuid.UUID,
	signal JobSignal,
) (JobSnapshot, bool) {
	snapshot, found, _ := r.SignalContext(ctx, id, signal)

	return snapshot, found
}

// All returns every currently buffered line and the total dropped count.
func (b *jobBuffer) All() ([]string, int) {
	lines, _, dropped := b.Read(0, 0)

	return lines, dropped
}
