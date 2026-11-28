package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestTermSafe(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain text\tand tabs\n", "plain text\tand tabs\n"},
		{"日本語の項目 #12\n", "日本語の項目 #12\n"},
		{"windows line\r\n", "windows line\r\n"},
		{"\x1b]0;title\ared \x1b[31mtext", `\x1b]0;title\ared \x1b[31mtext`},
		{"progress 10%\rprogress 100%", `progress 10%\rprogress 100%`},
		{"del\x7f nul\x00", `del\x7f nul\x00`},
		{"c1 \u009b31m", `c1 \u009b31m`},
		{"raw c1 byte \x9b31m", `raw c1 byte \x9b31m`},
		{"bidi \u202egnp.exe", `bidi \u202egnp.exe`},
		{"replacement \ufffd stays", "replacement \ufffd stays"},
	} {
		if got := termSafe(tc.in); got != tc.want {
			t.Errorf("termSafe(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTermWriter(t *testing.T) {
	// A file is not a terminal: the text goes as it is.
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if w := termWriter(f); w != f {
		t.Errorf("termWriter of a file = %T, want the file", w)
	}

	var b bytes.Buffer
	w := &safeWriter{w: &b}
	in := "a\x1b[2Jb\n"
	if n, err := w.Write([]byte(in)); err != nil || n != len(in) {
		t.Fatalf("Write = %d, %v, want %d, nil", n, err, len(in))
	}
	if got, want := b.String(), `a\x1b[2Jb`+"\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}
