package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ikawaha/acron/internal/config"
)

func TestTaskName(t *testing.T) {
	def := filepath.Join(string(filepath.Separator)+"home", "me", ".acron")
	if got := taskName(`PC\me`, def, def); got != "acron-PC_me" {
		t.Errorf("default home: %q", got)
	}
	other := taskName("me", filepath.Join(string(filepath.Separator)+"tmp", "x"), def)
	if !strings.HasPrefix(other, "acron-me-") || len(other) != len("acron-me-")+8 {
		t.Errorf("other home: %q", other)
	}
	if taskName("a b:c", def, def) != "acron-a_b_c" {
		t.Errorf("unsafe characters: %q", taskName("a b:c", def, def))
	}
}

func TestTaskXML(t *testing.T) {
	b := taskXML("S-1-5-21-1", `C:\Program Files\acron & co\acron.exe`, `C:\Users\me\.acron\service.env`, `C:\Users\me\.acron`)
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE || len(b)%2 != 0 {
		t.Fatalf("not UTF-16 LE with a BOM: % x", b[:4])
	}
	u := make([]uint16, 0, len(b)/2-1)
	for i := 2; i < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	x := string(utf16.Decode(u))
	for _, want := range []string{
		`encoding="UTF-16"`,
		`<UserId>S-1-5-21-1</UserId>`,
		`<LogonTrigger>`,
		`<LogonType>InteractiveToken</LogonType>`,
		`<RunLevel>LeastPrivilege</RunLevel>`,
		`<Command>C:\Program Files\acron &amp; co\acron.exe</Command>`,
		`<Arguments>daemon -env "C:\Users\me\.acron\service.env"</Arguments>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<RestartOnFailure>`,
		`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`,
	} {
		if !strings.Contains(x, want) {
			t.Errorf("task lacks %s:\n%s", want, x)
		}
	}
}

func TestServiceEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ACRON_LANG", "ja")
	t.Setenv("CLAUDE_CONFIG_DIR", "/x=y")
	path, err := writeServiceEnv(&config.Config{Home: home, Addr: "127.0.0.1:7319"})
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, serviceEnvFile) {
		t.Errorf("path = %s", path)
	}
	for _, k := range []string{"ACRON_HOME", "ACRON_ADDR", "ACRON_LANG", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	if err := loadServiceEnv(path); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"ACRON_HOME": home, "ACRON_ADDR": "127.0.0.1:7319", "ACRON_LANG": "ja", "CLAUDE_CONFIG_DIR": "/x=y"} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	bad := filepath.Join(home, "bad.env")
	os.WriteFile(bad, []byte("# a comment\nnot a line\n"), 0o600)
	if err := loadServiceEnv(bad); err == nil {
		t.Error("a line without = was taken")
	}
}
