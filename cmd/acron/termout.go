package main

import (
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// stdout and stderr are where the commands write. What they write holds text
// from outside (the output of runs, the items and the errors of checks), and
// on a terminal its control characters could move the cursor, rewrite what
// was written before, or send sequences the terminal acts on; there they are
// written as escapes. Into a file or a pipe the text goes as it is.
var (
	stdout io.Writer = termWriter(os.Stdout)
	stderr io.Writer = termWriter(os.Stderr)
)

func termWriter(f *os.File) io.Writer {
	if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		return &safeWriter{w: f}
	}
	return f
}

// safeWriter writes the control characters of each write as escapes, except
// tabs, newlines and a carriage return before a newline.
type safeWriter struct{ w io.Writer }

func (s *safeWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(s.w, termSafe(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// termSafe writes as escapes what a terminal could act on: the C0 and C1
// control characters but tabs and line ends, DEL, bytes that are not UTF-8,
// and the characters that change the direction of the text.
func termSafe(s string) string {
	i := strings.IndexFunc(s, func(r rune) bool { return unsafeRune(r) })
	if i < 0 {
		return s
	}
	var b strings.Builder
	b.WriteString(s[:i])
	for s = s[i:]; s != ""; {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && n == 1:
			b.WriteString(`\x` + strconv.FormatUint(uint64(s[0])|0x100, 16)[1:])
		case r == utf8.RuneError:
			b.WriteString(s[:n]) // U+FFFD itself
		case r == '\r' && strings.HasPrefix(s[1:], "\n"):
			b.WriteByte('\r')
		case unsafeRune(r):
			q := strconv.QuoteToASCII(string(r))
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	switch {
	case r == '\t' || r == '\n':
		return false
	case r < 0x20 || r == 0x7f || r >= 0x80 && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	case r == utf8.RuneError:
		return true // may be a byte that is not UTF-8; termSafe tells
	}
	return false
}
