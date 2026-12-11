// Package pathglob matches slash-separated relative paths against the glob
// patterns hook matchers and scoped rules share, so one pattern means the same
// thing in both.
//
// The syntax follows the patterns Claude Code rules, Cursor rules, and GitHub
// Copilot instructions document:
//
//   - `*` matches any run of characters inside one path segment.
//   - `**` as a whole segment matches zero or more segments, so `**/*.go`
//     matches `main.go` and `cmd/app/main.go`.
//   - `?` matches one character other than `/`.
//   - `[abc]`, `[a-z]`, and `[!abc]` or `[^abc]` match one character from, or
//     not from, the set. They never match `/`: a negated set excludes it, a
//     positive set leaves a literal `/` out, and a positive range that spans
//     `/` is refused.
//   - `{a,b}` matches either alternative, and alternatives may nest.
//   - `\` makes the next character literal.
//
// A brace group with no comma, such as `{a}`, is literal text.
package pathglob

import (
	"errors"
	"regexp"
	"strings"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
)

const (
	separator = '/'

	anySegments       = "(?:.*/)?"
	anyText           = ".*"
	anyInSegment      = "[^/]*"
	oneInSegment      = "[^/]"
	expressionStart   = "^"
	expressionEnd     = "$"
	groupStart        = "(?:"
	groupEnd          = ")"
	alternative       = "|"
	classStart        = "["
	classNegatedStart = "[^/"
	classEnd          = "]"
)

// Compile translates pattern into an anchored regular expression.
//
// A pattern with an unclosed `[` or `{`, or a trailing `\`, fails with
// commerr.ErrValidationFailed.
func Compile(pattern string) (*regexp.Regexp, error) {
	parsed := parser{pattern: pattern, escapedAt: -1}

	body, err := parsed.sequence(false)
	if err != nil {
		return nil, ctxerrors.Wrapf(err, "parse glob %q", pattern)
	}

	expression, err := regexp.Compile(expressionStart + body + expressionEnd)
	if err != nil {
		return nil, ctxerrors.Wrapf(
			errors.Join(commerr.ErrValidationFailed, err),
			"compile glob %q",
			pattern,
		)
	}

	return expression, nil
}

// Validate reports whether pattern compiles.
func Validate(pattern string) error {
	_, err := Compile(pattern)

	return err
}

// Match reports whether the slash-separated relative path matches pattern. An
// invalid pattern matches nothing.
func Match(pattern string, path string) bool {
	expression, err := Compile(pattern)
	if err != nil {
		return false
	}

	return expression.MatchString(path)
}

type parser struct {
	pattern string
	index   int

	// groupDepth is how many brace groups the parser is inside.
	groupDepth int
	// escapedAt is the index of the last byte read as an escaped literal, or
	// -1 when none was.
	escapedAt int
}

// sequence reads pattern text up to the end, or inside a brace group up to the
// `,` or `}` that ends the current alternative, and returns its expression.
func (p *parser) sequence(inGroup bool) (string, error) {
	var expression strings.Builder

	for p.index < len(p.pattern) {
		character := p.pattern[p.index]

		if inGroup && (character == ',' || character == '}') {
			return expression.String(), nil
		}

		part, err := p.element()
		if err != nil {
			return "", err
		}

		expression.WriteString(part)
	}

	if inGroup {
		return "", ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"unclosed brace group",
		)
	}

	return expression.String(), nil
}

// element reads one pattern element at the current index.
func (p *parser) element() (string, error) {
	character := p.pattern[p.index]

	switch character {
	case '*':
		return p.star(), nil
	case '?':
		p.index++

		return oneInSegment, nil
	case '[':
		return p.class()
	case '{':
		return p.group()
	case '\\':
		if p.index+1 >= len(p.pattern) {
			return "", ctxerrors.Wrap(
				commerr.ErrValidationFailed,
				"pattern ends with an escape",
			)
		}

		p.index += 2
		p.escapedAt = p.index - 1

		return regexp.QuoteMeta(p.pattern[p.index-1 : p.index]), nil
	default:
		p.index++

		// The byte is copied as it is. Converting a byte to a string would
		// read it as a code point and rewrite every byte of a non-ASCII
		// character into a different character.
		return regexp.QuoteMeta(p.pattern[p.index-1 : p.index]), nil
	}
}

// star reads `*` or `**`. A `**` that is a whole segment followed by `/`
// matches zero or more directories; any other `**` matches any text.
func (p *parser) star() string {
	isDouble := p.index+1 < len(p.pattern) && p.pattern[p.index+1] == '*'
	if !isDouble {
		p.index++

		return anyInSegment
	}

	startsSegment := p.index == 0 || p.followsSegmentStart()
	endsSegment := p.index+2 < len(p.pattern) &&
		p.pattern[p.index+2] == separator

	if startsSegment && endsSegment {
		p.index += 3

		return anySegments
	}

	p.index += 2

	return anyText
}

// followsSegmentStart reports whether the byte before a `**` starts a new
// segment: a separator, or the `{` or `,` that opens a brace alternative.
// Outside a brace group, or when escaped, `{` and `,` are plain text.
func (p *parser) followsSegmentStart() bool {
	previousIndex := p.index - 1
	previous := p.pattern[previousIndex]

	if previous == separator {
		return true
	}

	opensAlternative := previous == '{' || previous == ','

	return opensAlternative && p.groupDepth > 0 &&
		p.escapedAt != previousIndex
}

// class reads a bracket expression. Its members are kept literal except for
// ranges, and it never matches the path separator.
func (p *parser) class() (string, error) {
	start := p.index
	p.index++

	opening := classStart
	if p.index < len(p.pattern) &&
		(p.pattern[p.index] == '!' || p.pattern[p.index] == '^') {
		opening = classNegatedStart
		p.index++
	}

	var (
		members strings.Builder
		scan    classScan
	)

	for first := true; p.index < len(p.pattern); first = false {
		if p.pattern[p.index] == ']' && !first {
			p.index++

			return opening + members.String() + classEnd, nil
		}

		member, err := p.classMemberAt(opening == classStart, &scan)
		if err != nil {
			return "", err
		}

		members.WriteString(member)
	}

	return "", ctxerrors.Wrapf(
		commerr.ErrValidationFailed,
		"unclosed bracket expression at %d",
		start,
	)
}

// classMemberAt reads the member at the current index and returns the text it
// adds to the expression. In a positive set the scan keeps the separator out.
func (p *parser) classMemberAt(
	positive bool,
	scan *classScan,
) (string, error) {
	character := p.pattern[p.index]
	escaped := false

	if character == '\\' && p.index+1 < len(p.pattern) {
		p.index++
		character = p.pattern[p.index]
		escaped = true
	}

	p.index++

	if !positive {
		return classMember(character), nil
	}

	isRangeOperator := !escaped && character == '-' &&
		p.index < len(p.pattern) && p.pattern[p.index] != ']'

	keep, err := scan.member(character, isRangeOperator)
	if err != nil {
		return "", err
	}

	if !keep {
		return "", nil
	}

	return classMember(character), nil
}

// classScan follows the members of a positive bracket set so it can keep the
// separator out of it.
type classScan struct {
	low     byte
	hasLow  bool
	inRange bool
}

// member records one member of a positive set. It reports whether the member
// belongs in the expression: a literal separator does not. A range that
// spans the separator fails with commerr.ErrValidationFailed.
func (c *classScan) member(character byte, isRangeOperator bool) (bool, error) {
	if isRangeOperator && c.hasLow && !c.inRange {
		c.inRange = true

		return true, nil
	}

	if c.inRange {
		c.inRange = false
		c.hasLow = false

		if c.low <= separator && character >= separator {
			return false, ctxerrors.Wrap(
				commerr.ErrValidationFailed,
				"bracket range includes the path separator",
			)
		}

		return true, nil
	}

	c.low = character
	c.hasLow = true

	return character != separator, nil
}

// classMember escapes one bracket member. A hyphen stays a range operator.
func classMember(character byte) string {
	switch character {
	case '\\', ']', '[', '^':
		return `\` + string([]byte{character})
	default:
		return string([]byte{character})
	}
}

// group reads a brace group. A group without a top-level comma is literal.
func (p *parser) group() (string, error) {
	start := p.index
	p.index++
	p.groupDepth++

	defer func() { p.groupDepth-- }()

	alternatives := make([]string, 0)

	for {
		alternativeExpression, err := p.sequence(true)
		if err != nil {
			return "", ctxerrors.Wrapf(err, "brace group at %d", start)
		}

		alternatives = append(alternatives, alternativeExpression)

		closing := p.pattern[p.index]
		p.index++

		if closing == '}' {
			break
		}
	}

	if len(alternatives) == 1 {
		return regexp.QuoteMeta("{") + alternatives[0] +
			regexp.QuoteMeta("}"), nil
	}

	return groupStart + strings.Join(alternatives, alternative) + groupEnd, nil
}
