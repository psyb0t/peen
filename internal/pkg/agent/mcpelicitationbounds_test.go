package agent

import (
	"strings"
	"testing"

	"github.com/psyb0t/elelem/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A server chooses the field names, types and choices, so each is cut to the
// same bound as the rest of the question.
func TestMCPElicitationQuestionBoundsFieldNamesTypesAndChoices(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", mcpElicitationFieldMaxBytes*4)
	name := "n" + long

	question := newMCPElicitationQuestion("docs", "Which?",
		mcpElicitationSchema{
			Properties: map[string]mcpElicitationProperty{
				name: {
					Type: long,
					Enum: []string{long, long, long},
				},
			},
		})

	require.Len(t, question.Fields, 1)

	field := question.Fields[0]
	assert.LessOrEqual(t, len(field.Name), mcpElicitationFieldMaxBytes)
	assert.LessOrEqual(t, len(field.Type), mcpElicitationFieldMaxBytes)
	assert.LessOrEqual(t, len(field.Choices), mcpElicitationFieldMaxBytes)
	assert.LessOrEqual(t, len(question.Single), mcpElicitationFieldMaxBytes)
}

func TestMCPElicitationQuestionKeepsShortFieldsAsTheyAre(t *testing.T) {
	t.Parallel()

	question := newMCPElicitationQuestion("docs", "Which?",
		mcpElicitationSchema{
			Properties: map[string]mcpElicitationProperty{
				"color": {
					Type: mcpSchemaTypeString,
					Enum: []string{"red", "blue"},
				},
			},
		})

	require.Len(t, question.Fields, 1)
	assert.Equal(t, "color", question.Fields[0].Name)
	assert.Equal(t, mcpSchemaTypeString, question.Fields[0].Type)
	assert.Equal(t, "red, blue", question.Fields[0].Choices)
	assert.Equal(t, "color", question.Single)
}

// A reply that is not a finite number cannot be sent to the server as JSON,
// so the user is asked again instead.
func TestParseMCPElicitationReplyRejectsNonFiniteNumbers(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		kind     string
		reply    string
		accepted bool
	}{
		{name: "nan number", kind: mcpSchemaTypeNumber, reply: "nan"},
		{name: "NaN number", kind: mcpSchemaTypeNumber, reply: "NaN"},
		{name: "inf number", kind: mcpSchemaTypeNumber, reply: "inf"},
		{name: "plus Inf number", kind: mcpSchemaTypeNumber, reply: "+Inf"},
		{
			name: "minus infinity number", kind: mcpSchemaTypeNumber,
			reply: "-Infinity",
		},
		{name: "inf integer", kind: mcpSchemaTypeInteger, reply: "inf"},
		{name: "nan integer", kind: mcpSchemaTypeInteger, reply: "nan"},
		{
			name: "finite number", kind: mcpSchemaTypeNumber,
			reply: "2.5", accepted: true,
		},
		{
			name: "finite integer", kind: mcpSchemaTypeInteger,
			reply: "7", accepted: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			schema := mcpElicitationSchema{
				Properties: map[string]mcpElicitationProperty{
					"value": {Type: tc.kind},
				},
			}

			result, problem := parseMCPElicitationReply(tc.reply, schema)

			if tc.accepted {
				assert.Empty(t, problem)
				assert.Equal(t, mcp.ElicitActionAccept, result.Action)

				return
			}

			assert.NotEmpty(t, problem)
		})
	}
}
