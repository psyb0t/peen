package db

import (
	"sync"
	"testing"

	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/schema"
)

// gorm builds the conditions of Save and Delete on a model value from the
// primary key it knows. A table whose key is not a field called ID has to
// say so, or those calls get no key to work with.
func TestCompositeKeyModelsDeclareTheirPrimaryKey(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name  string
		model any
		want  []string
	}{
		{
			name:  "turn opening notice",
			model: &models.TurnOpeningNotice{},
			want:  []string{"turn_id", "notice_id"},
		},
		{
			name:  "telegram message",
			model: &models.TelegramMessage{},
			want:  []string{"chat_id", "message_id"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := schema.Parse(
				testCase.model,
				&sync.Map{},
				schema.NamingStrategy{},
			)
			require.NoError(t, err)

			keys := make([]string, 0, len(parsed.PrimaryFields))
			for _, field := range parsed.PrimaryFields {
				keys = append(keys, field.DBName)
			}

			assert.Equal(t, testCase.want, keys)
		})
	}
}
