package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// checkClausesDeadline is how long a parse may take before it counts as
// stuck.
const checkClausesDeadline = 2 * time.Second

func TestCheckClauses(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "two clauses sorted",
			sql: "CREATE TABLE t (a INT CHECK (a > 0), " +
				"b TEXT CHECK (length(b) < 5))",
			want: []string{"CHECK (a > 0)", "CHECK (length(b) < 5)"},
		},
		{
			name: "lower case keyword and no space before the parenthesis",
			sql:  "create table t (a int check(a in (1, 2)))",
			want: []string{"check(a in (1,2))"},
		},
		{
			name: "no clause",
			sql:  "CREATE TABLE t (a INT)",
			want: []string{},
		},
		{
			name: "column named like the keyword at the end",
			sql:  "CREATE TABLE t (a INT, last_check INT)",
			want: []string{},
		},
		{
			name: "keyword inside a word followed by a parenthesis",
			sql:  "CREATE TABLE t (a INT DEFAULT (1), recheck (2))",
			want: []string{},
		},
		{
			name: "keyword in a trailing comment",
			sql:  "CREATE TABLE t (a INT) -- see CHECK",
			want: []string{},
		},
		{
			name: "keyword right after a closing parenthesis",
			sql:  "CREATE TABLE t (a INT DEFAULT (1))CHECK",
			want: []string{},
		},
		{
			name: "clause that never closes",
			sql:  "CREATE TABLE t (a INT CHECK (a > (1)",
			want: []string{},
		},
		{
			name: "real clause after a stray keyword",
			sql:  "CREATE TABLE t (check_it INT, a INT CHECK (a > 0))",
			want: []string{"CHECK (a > 0)"},
		},
		{
			name: "non-ascii text before a clause",
			sql:  "CREATE TABLE t (ß INT CHECK (a > 0))",
			want: []string{"CHECK (a > 0)"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			// A parser that does not stop must show as a failure, not as
			// a test run that never ends.
			type outcome struct {
				clauses  []string
				panicked any
			}

			done := make(chan outcome, 1)

			go func() {
				var result outcome

				defer func() {
					result.panicked = recover()
					done <- result
				}()

				result.clauses = checkClauses(testCase.sql)
			}()

			select {
			case result := <-done:
				assert.Nil(t, result.panicked)
				assert.Equal(t, testCase.want, result.clauses)
			case <-time.After(checkClausesDeadline):
				t.Fatalf("checkClauses did not return within %s",
					checkClausesDeadline)
			}
		})
	}
}
