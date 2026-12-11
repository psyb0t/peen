package pathglob

import (
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatch(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		{name: "star in root", pattern: "*.md", path: "README.md", want: true},
		{name: "star stays in segment", pattern: "*.md", path: "docs/a.md"},
		{name: "double star prefix at root", pattern: "**/*.go", path: "main.go", want: true},
		{name: "double star prefix nested", pattern: "**/*.go", path: "cmd/app/main.go", want: true},
		{name: "double star wrong extension", pattern: "**/*.go", path: "cmd/main.py"},
		{name: "directory then everything", pattern: "src/**/*", path: "src/a/b.ts", want: true},
		{name: "directory then everything direct", pattern: "src/**/*", path: "src/b.ts", want: true},
		{name: "trailing double star", pattern: "src/**", path: "src/a/b", want: true},
		{name: "trailing double star other dir", pattern: "src/**", path: "lib/a"},
		{name: "middle double star", pattern: "a/**/b.txt", path: "a/b.txt", want: true},
		{name: "middle double star deep", pattern: "a/**/b.txt", path: "a/x/y/b.txt", want: true},
		{name: "question mark", pattern: "file?.txt", path: "file1.txt", want: true},
		{name: "question mark not separator", pattern: "a?b", path: "a/b"},
		{name: "brace alternatives", pattern: "src/*.{ts,tsx}", path: "src/app.tsx", want: true},
		{name: "brace alternatives miss", pattern: "src/*.{ts,tsx}", path: "src/app.js"},
		{name: "nested braces", pattern: "{a,b{c,d}}.txt", path: "bd.txt", want: true},
		{name: "brace with double star", pattern: "{**/*.ts,docs/*.md}", path: "x/y.ts", want: true},
		{name: "literal single brace", pattern: "{a}.txt", path: "{a}.txt", want: true},
		{name: "bracket set", pattern: "file[0-9].txt", path: "file7.txt", want: true},
		{name: "bracket set miss", pattern: "file[0-9].txt", path: "fileA.txt"},
		{name: "negated bracket", pattern: "file[!0-9].txt", path: "fileA.txt", want: true},
		{name: "caret negated bracket", pattern: "file[^0-9].txt", path: "file1.txt"},
		{name: "negated bracket never separator", pattern: "a[!x]b", path: "a/b"},
		{name: "escaped bracket", pattern: `photos \[2024/**`, path: "photos [2024/a.jpg", want: true},
		{name: "regex metacharacters literal", pattern: "a+b(c).txt", path: "a+b(c).txt", want: true},
		{name: "dot is literal", pattern: "*.go", path: "mainxgo"},
		{name: "invalid pattern matches nothing", pattern: "photos [2024/**", path: "photos [2024/a.jpg"},
		{name: "non-ASCII literal", pattern: "café.txt", path: "café.txt", want: true},
		{name: "non-ASCII literal other text", pattern: "café.txt", path: "cafe.txt"},
		//nolint:gosmopolitan // A non-Latin path is the case under test.
		{name: "non-ASCII directory", pattern: "**/日本/*.md", path: "docs/日本/a.md", want: true},
		{name: "question mark is one character", pattern: "caf?.txt", path: "café.txt", want: true},
		{name: "non-ASCII bracket member", pattern: "[éè].txt", path: "è.txt", want: true},
		{name: "non-ASCII bracket member miss", pattern: "[éè].txt", path: "e.txt"},
		{name: "non-ASCII negated bracket", pattern: "[!é]x", path: "éx"},
		{name: "non-ASCII negated bracket other", pattern: "[!é]x", path: "ax", want: true},
		{name: "non-ASCII range", pattern: "[à-ä].txt", path: "ã.txt", want: true},
		{name: "escaped non-ASCII", pattern: `\é.txt`, path: "é.txt", want: true},
		{name: "positive set never matches separator", pattern: "a[x/]b", path: "a/b"},
		{name: "positive set keeps other members", pattern: "a[x/]b", path: "axb", want: true},
		{name: "negated range over separator", pattern: "a[!+-9]b", path: "axb", want: true},
		{name: "comma outside a group is literal before double star", pattern: "a,**/b", path: "a,b"},
		{name: "comma outside a group, double star is any text", pattern: "a,**/b", path: "a,x/b", want: true},
		{name: "escaped brace before double star is literal", pattern: `\{**/b`, path: "{b"},
		{name: "escaped brace before double star, any text", pattern: `\{**/b`, path: "{x/b", want: true},
		{name: "brace alternative starts a segment", pattern: "{a,**/b}", path: "b", want: true},
		{name: "second alternative starts a segment", pattern: "{a,**/b}", path: "x/y/b", want: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, Match(tc.pattern, tc.path))
		})
	}
}

func TestValidateRejectsMalformedPatterns(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		pattern string
	}{
		{name: "unclosed bracket", pattern: "a[bc"},
		{name: "unclosed brace", pattern: "{a,b"},
		{name: "trailing escape", pattern: `a\`},
		{name: "bracket with only negation", pattern: "a[!"},
		{name: "positive range over separator", pattern: "a[+-9]b"},
		{name: "positive range starting at separator", pattern: "a[/-9]b"},
		{name: "positive set of only the separator", pattern: "a[/]b"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.ErrorIs(t, Validate(tc.pattern), commerr.ErrValidationFailed)
		})
	}
}

func TestValidateAcceptsWellFormedPatterns(t *testing.T) {
	t.Parallel()

	for _, pattern := range []string{
		"**/*.go",
		"src/**/*.{ts,tsx}",
		"[]a]",
		"a,b}",
		"",
	} {
		require.NoError(t, Validate(pattern), pattern)
	}
}
