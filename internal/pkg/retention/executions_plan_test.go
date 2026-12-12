package retention

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/psyb0t/peen/internal/pkg/db/models"
	"github.com/psyb0t/peen/internal/pkg/db/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// sqlCapture records the statements a GORM session runs.
type sqlCapture struct {
	statements []string
}

//nolint:ireturn // gorm's logger interface requires this return type.
func (c *sqlCapture) LogMode(logger.LogLevel) logger.Interface { return c }

func (c *sqlCapture) Info(context.Context, string, ...any) {}

func (c *sqlCapture) Warn(context.Context, string, ...any) {}

func (c *sqlCapture) Error(context.Context, string, ...any) {}

func (c *sqlCapture) Trace(
	_ context.Context,
	_ time.Time,
	statement func() (string, int64),
	_ error,
) {
	sql, _ := statement()
	c.statements = append(c.statements, sql)
}

// The selection runs every pass over every terminal execution, so it must
// not scan an execution's rows or the child tables.
func TestPrunableExecutionsReadsThroughIndexes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.finished(models.ExecutionStateCompleted, 1, h.oldFinish())

	capture := &sqlCapture{}
	query := repositories.Use(h.handle.GormDB.Session(
		&gorm.Session{Logger: capture}))

	found, err := query.Execution.WithContext(t.Context()).
		PrunableExecutions(h.cutoff(), time.Time{}, "", 10)
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.NotEmpty(t, capture.statements)

	// nosemgrep // Explains the query Peen itself just ran, no outside input.
	rows, err := h.handle.SQLDB().QueryContext(t.Context(),
		"EXPLAIN QUERY PLAN "+capture.statements[len(capture.statements)-1])
	require.NoError(t, err)

	t.Cleanup(func() { assert.NoError(t, rows.Close()) })

	var plan []string

	for rows.Next() {
		var identity, parent, unused int

		var detail string

		require.NoError(t, rows.Scan(&identity, &parent, &unused, &detail))

		plan = append(plan, detail)
	}

	require.NoError(t, rows.Err())

	joined := strings.Join(plan, "\n")

	assert.Contains(t, joined,
		"SEARCH execution USING INDEX executions_state_created_at_id_index")
	assert.Contains(t, joined, "SEARCH event USING")
	assert.Contains(t, joined, "SEARCH activity USING")

	for _, detail := range plan {
		if strings.HasPrefix(detail, "SCAN ") {
			assert.Contains(t, detail, "INDEX",
				"a full table scan in the plan:\n%s", joined)
		}
	}
}
