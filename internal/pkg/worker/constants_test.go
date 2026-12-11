package worker_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/worker"
	"github.com/stretchr/testify/assert"
)

func TestContainerNameIsDerivedFromSessionAlone(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()

	name := worker.ContainerName(sessionID)

	assert.Equal(t, name, worker.ContainerName(sessionID))
	assert.Contains(t, name, sessionID.String())
	assert.NotEqual(t, name, worker.ContainerName(uuid.New()))
}

func TestOwnedBy(t *testing.T) {
	t.Parallel()

	sessionID := uuid.New()
	otherSessionID := uuid.New()

	testCases := []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{
			name:   "labels from ContainerLabels",
			labels: worker.ContainerLabels(sessionID),
			want:   true,
		},
		{name: "nil labels", labels: nil, want: false},
		{name: "empty labels", labels: map[string]string{}, want: false},
		{
			name:   "another session",
			labels: worker.ContainerLabels(otherSessionID),
			want:   false,
		},
		{
			name: "managed label missing",
			labels: map[string]string{
				worker.LabelSession: sessionID.String(),
			},
			want: false,
		},
		{
			name: "managed label with a wrong value",
			labels: map[string]string{
				worker.LabelManaged: "false",
				worker.LabelSession: sessionID.String(),
			},
			want: false,
		},
		{
			name: "session label missing",
			labels: map[string]string{
				worker.LabelManaged: worker.LabelManagedValue,
			},
			want: false,
		},
		{
			name: "session label with a wrong value",
			labels: map[string]string{
				worker.LabelManaged: worker.LabelManagedValue,
				worker.LabelSession: "",
			},
			want: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, worker.OwnedBy(tc.labels, sessionID))
		})
	}
}
