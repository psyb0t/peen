package commander

import (
	"bufio"
	"io"
	"unicode/utf8"
)

const (
	// maxOutputLineBytes is the longest piece of output a stream delivers as
	// one line. A longer line arrives in pieces of at most this size, cut on
	// a UTF-8 character boundary, so one long line never ends the stream.
	maxOutputLineBytes = 64 << 10

	// initialLineBufferBytes is where a stream's line buffer starts. It
	// grows up to maxOutputLineBytes as long lines need it.
	initialLineBufferBytes = 4 << 10

	// maxStderrTailBytes bounds the stderr a process keeps for the error
	// Wait returns, so a long-running process that logs to stderr does not
	// hold all of it in memory.
	maxStderrTailBytes = 64 << 10
)

// newLineScanner reads r line by line and never stops on a long line.
func newLineScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, initialLineBufferBytes), maxOutputLineBytes)
	scanner.Split(scanLinesInPieces)

	return scanner
}

// scanLinesInPieces is bufio.ScanLines, except that a line with no newline
// in a full buffer is returned as a piece instead of failing the scan with
// bufio.ErrTooLong. The piece ends before an incomplete UTF-8 character, so
// every piece of valid text is itself valid text.
func scanLinesInPieces(data []byte, atEOF bool) (int, []byte, error) {
	advance, token, err := bufio.ScanLines(data, atEOF)
	if err != nil || advance > 0 || token != nil {
		//nolint:wrapcheck // A split function hands bufio.Scanner the result.
		return advance, token, err
	}

	if len(data) < maxOutputLineBytes {
		return 0, nil, nil
	}

	cut := runeBoundary(data[:maxOutputLineBytes])

	return cut, data[:cut], nil
}

// runeBoundary returns the length of piece without a trailing incomplete
// UTF-8 character. Bytes that are not UTF-8 at all are left whole.
func runeBoundary(piece []byte) int {
	cut := len(piece)

	for back := 1; back <= utf8.UTFMax && back <= len(piece); back++ {
		start := len(piece) - back
		if !utf8.RuneStart(piece[start]) {
			continue
		}

		if !utf8.FullRune(piece[start:]) {
			cut = start
		}

		break
	}

	if cut == 0 {
		return len(piece)
	}

	return cut
}

// appendStderr records one stderr line for the error Wait returns and drops
// the oldest lines once more than maxStderrTailBytes are kept.
func (p *process) appendStderr(line string) {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()

	p.stderrBuffer = append(p.stderrBuffer, line)
	p.stderrBytes += len(line) + 1

	for p.stderrBytes > maxStderrTailBytes && len(p.stderrBuffer) > 1 {
		p.stderrBytes -= len(p.stderrBuffer[0]) + 1
		p.stderrBuffer = p.stderrBuffer[1:]
	}
}
