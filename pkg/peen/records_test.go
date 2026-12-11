package peen_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/psyb0t/peen/internal/pkg/http/api"
	"github.com/psyb0t/peen/pkg/peen"
	"github.com/stretchr/testify/assert"
)

// jsonFieldNames lists the JSON keys a struct type encodes.
func jsonFieldNames(recordType reflect.Type) []string {
	names := make([]string, 0, recordType.NumField())

	for field := range recordType.Fields() {
		if !field.IsExported() {
			continue
		}

		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}

		if name == "" {
			name = field.Name
		}

		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// A public record is filled by encoding the internal API value and decoding
// it into the record, so a field the record lacks is dropped without an
// error. Every record must carry exactly the fields its API type has.
func TestPublicRecordsCarryEveryAPIField(t *testing.T) {
	t.Parallel()

	pairs := []struct {
		public, internal reflect.Type
	}{
		{reflect.TypeFor[peen.AgentRun](), reflect.TypeFor[api.AgentRun]()},
		{reflect.TypeFor[peen.AgentRunCancelResponse](), reflect.TypeFor[api.AgentRunCancelResponse]()},
		{reflect.TypeFor[peen.AgentRunCompaction](), reflect.TypeFor[api.AgentRunCompaction]()},
		{reflect.TypeFor[peen.AgentRunCompactionPage](), reflect.TypeFor[api.AgentRunCompactionPage]()},
		{reflect.TypeFor[peen.AgentRunEvent](), reflect.TypeFor[api.AgentRunEvent]()},
		{reflect.TypeFor[peen.AgentRunEventPage](), reflect.TypeFor[api.AgentRunEventPage]()},
		{reflect.TypeFor[peen.AgentRunMessage](), reflect.TypeFor[api.AgentRunMessage]()},
		{reflect.TypeFor[peen.AgentRunMessagePage](), reflect.TypeFor[api.AgentRunMessagePage]()},
		{reflect.TypeFor[peen.AgentRunPage](), reflect.TypeFor[api.AgentRunPage]()},
		{reflect.TypeFor[peen.Compaction](), reflect.TypeFor[api.Compaction]()},
		{reflect.TypeFor[peen.CompactionPage](), reflect.TypeFor[api.CompactionPage]()},
		{reflect.TypeFor[peen.ContextSnapshot](), reflect.TypeFor[api.ContextSnapshot]()},
		{reflect.TypeFor[peen.ContextManifestEntry](), reflect.TypeFor[api.ContextManifestEntry]()},
		{reflect.TypeFor[peen.Job](), reflect.TypeFor[api.Job]()},
		{reflect.TypeFor[peen.JobOutput](), reflect.TypeFor[api.JobOutput]()},
		{reflect.TypeFor[peen.JobOutputLine](), reflect.TypeFor[api.JobOutputLine]()},
		{reflect.TypeFor[peen.JobPage](), reflect.TypeFor[api.JobPage]()},
		{reflect.TypeFor[peen.JobSignalRecord](), reflect.TypeFor[api.JobSignalRecord]()},
		{reflect.TypeFor[peen.JobSignalRecordPage](), reflect.TypeFor[api.JobSignalRecordPage]()},
		{reflect.TypeFor[peen.JobSignalResponse](), reflect.TypeFor[api.JobSignalResponse]()},
		{reflect.TypeFor[peen.ModelCall](), reflect.TypeFor[api.ModelCall]()},
		{reflect.TypeFor[peen.ModelCallPage](), reflect.TypeFor[api.ModelCallPage]()},
		{reflect.TypeFor[peen.ModelRun](), reflect.TypeFor[api.ModelRun]()},
		{reflect.TypeFor[peen.ModelRunPage](), reflect.TypeFor[api.ModelRunPage]()},
		{reflect.TypeFor[peen.PromptSnapshot](), reflect.TypeFor[api.PromptSnapshot]()},
		{reflect.TypeFor[peen.SessionNotice](), reflect.TypeFor[api.SessionNotice]()},
		{reflect.TypeFor[peen.SessionNoticePage](), reflect.TypeFor[api.SessionNoticePage]()},
		{reflect.TypeFor[peen.TranscriptEvent](), reflect.TypeFor[api.TranscriptEvent]()},
		{reflect.TypeFor[peen.TranscriptEventPage](), reflect.TypeFor[api.TranscriptEventPage]()},
		{reflect.TypeFor[peen.Turn](), reflect.TypeFor[api.Turn]()},
		{reflect.TypeFor[peen.TurnPage](), reflect.TypeFor[api.TurnPage]()},
	}

	// TranscriptEvent.parentToolCallId is a deprecated field kept for
	// callers' compatibility. The API has none, so it is always nil.
	deprecated := map[string][]string{
		"TranscriptEvent": {"parentToolCallId"},
	}

	for _, pair := range pairs {
		t.Run(pair.public.Name(), func(t *testing.T) {
			t.Parallel()

			public := slices.DeleteFunc(jsonFieldNames(pair.public),
				func(name string) bool {
					return slices.Contains(deprecated[pair.public.Name()], name)
				})

			assert.Equal(t, jsonFieldNames(pair.internal), public)
		})
	}
}
