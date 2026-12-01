package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSystemTimezone(t *testing.T) {
	t.Run("TZ", func(t *testing.T) {
		for v, want := range map[string]string{
			"Asia/Tokyo":  "Asia/Tokyo",
			":Asia/Tokyo": "Asia/Tokyo",
			"":            "UTC",
			"Mars/Base":   "",
			"/etc/foo":    "",
		} {
			t.Setenv("TZ", v)
			if got := SystemTimezone(); got != want {
				t.Errorf("TZ=%q: %q, want %q", v, got, want)
			}
		}
	})
	t.Run("localtime", func(t *testing.T) {
		t.Setenv("TZ", "")
		os.Unsetenv("TZ")
		dir := t.TempDir()
		link := filepath.Join(dir, "localtime")
		if err := os.Symlink("/var/db/timezone/zoneinfo/America/New_York", link); err != nil {
			t.Skip("no symlinks:", err)
		}
		prev := localtime
		localtime = link
		t.Cleanup(func() { localtime = prev })
		if got := SystemTimezone(); got != "America/New_York" {
			t.Errorf("got %q, want America/New_York", got)
		}
		localtime = filepath.Join(dir, "none")
		if got := SystemTimezone(); got != "" {
			t.Errorf("no link: got %q, want empty", got)
		}
	})
}

func TestEnsureTimezone(t *testing.T) {
	t.Setenv("TZ", "Asia/Tokyo")
	c := &Config{Home: t.TempDir()}

	// No file: the system's is written.
	name, loc, err := c.EnsureTimezone()
	if err != nil || name != "Asia/Tokyo" || loc == nil || loc.String() != "Asia/Tokyo" {
		t.Fatalf("got %q, %v, %v", name, loc, err)
	}
	b, _ := os.ReadFile(c.FilePath())
	if !strings.Contains(string(b), "timezone: Asia/Tokyo\n") || !strings.Contains(string(b), "# The time zone") {
		t.Errorf("file:\n%s", b)
	}

	// Once written, it stays when the system's changes.
	t.Setenv("TZ", "Europe/Paris")
	if name, _, _ := c.EnsureTimezone(); name != "Asia/Tokyo" {
		t.Errorf("after the system changed: %q, want Asia/Tokyo", name)
	}

	// A file with other content and no timezone keeps it.
	other := "# mine\nfoo: 1 # keep\n"
	if err := os.WriteFile(c.FilePath(), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if name, _, err := c.EnsureTimezone(); err != nil || name != "Europe/Paris" {
		t.Fatalf("got %q, %v", name, err)
	}
	b, _ = os.ReadFile(c.FilePath())
	if !strings.HasPrefix(string(b), "# mine\nfoo: 1 # keep\n") || !strings.Contains(string(b), "timezone: Europe/Paris\n") {
		t.Errorf("file:\n%s", b)
	}

	// A wrong name is an error, not replaced.
	for _, v := range []string{"Mars/Base", "Local"} {
		if err := os.WriteFile(c.FilePath(), []byte("timezone: "+v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.EnsureTimezone(); err == nil || !strings.Contains(err.Error(), "IANA") {
			t.Errorf("%s: err = %v", v, err)
		}
	}

	// The system's not known: nothing is written.
	c = &Config{Home: t.TempDir()}
	t.Setenv("TZ", "Mars/Base")
	if name, loc, err := c.EnsureTimezone(); name != "" || loc != nil || err != nil {
		t.Errorf("unknown: %q, %v, %v", name, loc, err)
	}
	if _, err := os.Stat(c.FilePath()); !os.IsNotExist(err) {
		t.Errorf("the file was written: %v", err)
	}
}

func TestHistory(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	if n, err := c.History(); n != 0 || err != nil {
		t.Errorf("no file: %d, %v", n, err)
	}
	for body, want := range map[string]int{"timezone: UTC\n": 0, "history: 300\n": 300} {
		if err := os.WriteFile(c.FilePath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, err := c.History(); n != want || err != nil {
			t.Errorf("%q: %d, %v", body, n, err)
		}
	}
	if err := os.WriteFile(c.FilePath(), []byte("history: -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.History(); err == nil {
		t.Error("history -1: no error")
	}
}

func TestHistoryDays(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	if d, set, err := c.HistoryDays(); d != 0 || set || err != nil {
		t.Errorf("no file: %d, %v, %v", d, set, err)
	}
	for _, tc := range []struct {
		body string
		days int
		set  bool
		ok   bool
	}{
		{"history: 300\n", 0, false, true},
		{"history_days: 30\n", 30, true, true},
		{"history_days: 0\n", 0, true, true}, // none
		{"history_days: -1\n", 0, false, false},
		{"history_days: 367\n", 0, false, false},
	} {
		if err := os.WriteFile(c.FilePath(), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		d, set, err := c.HistoryDays()
		if d != tc.days || set != tc.set || (err == nil) != tc.ok {
			t.Errorf("%q: %d, %v, %v", tc.body, d, set, err)
		}
	}
}

func TestNotify(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	if n, err := c.Notify(); err != nil || !n.OS || n.Repeat != DefaultRepeat {
		t.Errorf("no file: %+v, %v", n, err)
	}
	for body, want := range map[string]Notify{
		"notify:\n  os: false\n":           {OS: false, Repeat: DefaultRepeat},
		"notify:\n  repeat: 6h\n":          {OS: true, Repeat: 6 * time.Hour},
		"notify:\n  repeat: \"0\"\n":       {OS: true, Repeat: 0},
		"notify:\n  command: ~/bin/n.sh\n": {OS: true, Repeat: DefaultRepeat, Command: "~/bin/n.sh"},
		"notify:\n  missed: true\n":        {OS: true, Repeat: DefaultRepeat, Missed: true},
	} {
		if err := os.WriteFile(c.FilePath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, err := c.Notify(); err != nil || n != want {
			t.Errorf("%q: %+v, %v; want %+v", body, n, err, want)
		}
	}
	if err := os.WriteFile(c.FilePath(), []byte("notify:\n  repeat: often\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Notify(); err == nil {
		t.Error("repeat: often: no error")
	}
}

func TestLang(t *testing.T) {
	for _, tc := range []struct {
		name, env, file, locale, want string
		bad                           bool
	}{
		{name: "locale alone", locale: "ja_JP.UTF-8", want: "ja"},
		{name: "no locale", want: "en"},
		{name: "the file before the locale", file: "lang: ja\n", locale: "en_US.UTF-8", want: "ja"},
		{name: "the file in capitals", file: "lang: EN\n", locale: "ja_JP.UTF-8", want: "en"},
		{name: "ACRON_LANG before the file", env: "en", file: "lang: ja\n", want: "en"},
		{name: "a language acron does not have", file: "lang: fr\n", locale: "ja_JP.UTF-8", want: "ja", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ACRON_LANG", tc.env)
			t.Setenv("LC_ALL", "")
			t.Setenv("LC_MESSAGES", "")
			t.Setenv("LANG", tc.locale)
			c := &Config{Home: t.TempDir()}
			if tc.file != "" {
				if err := os.WriteFile(c.FilePath(), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := c.Lang()
			if got != tc.want || (err != nil) != tc.bad {
				t.Errorf("Lang() = %q, %v; want %q, error %v", got, err, tc.want, tc.bad)
			}
		})
	}
}

func TestName(t *testing.T) {
	for _, tc := range []struct {
		file, want string
		bad        bool
	}{
		{"", "", false},
		{"name: staging\n", "staging", false},
		{"name: '  デモ  '\n", "デモ", false},
		{"name: \"a\\tb\"\n", "", true},
		{"name: " + strings.Repeat("x", MaxName+1) + "\n", "", true},
	} {
		c := &Config{Home: t.TempDir()}
		if err := os.WriteFile(c.FilePath(), []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := c.Name()
		if got != tc.want || (err != nil) != tc.bad {
			t.Errorf("%q: Name() = %q, %v; want %q, error %v", tc.file, got, err, tc.want, tc.bad)
		}
	}
}

func TestMaxOutput(t *testing.T) {
	for _, tc := range []struct {
		file string
		want int64
		bad  bool
	}{
		{"", DefaultMaxOutput, false},
		{"log:\n  max_size: 50MiB\n", 50 << 20, false},
		{"log:\n  max_size: 500kb\n", 500_000, false},
		{"log:\n  max_size: 1.5GiB\n", 3 << 29, false},
		{"log:\n  max_size: 1048576\n", 1 << 20, false},
		{"log:\n  max_size: 0\n", 0, false},
		{"log:\n  max_size: 1KiB\n", DefaultMaxOutput, true}, // too small to keep anything useful
		{"log:\n  max_size: ten megabytes\n", DefaultMaxOutput, true},
		{"log:\n  max_size: -5MiB\n", DefaultMaxOutput, true},
	} {
		c := &Config{Home: t.TempDir()}
		if tc.file != "" {
			if err := os.WriteFile(c.FilePath(), []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.MaxOutput()
		if got != tc.want || (err != nil) != tc.bad {
			t.Errorf("%q: MaxOutput() = %d, %v; want %d, error %v", tc.file, got, err, tc.want, tc.bad)
		}
	}
}

func TestServer(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(c.FilePath(), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := c.Server(); err != nil || s.On() {
		t.Fatalf("no file: %+v, %v", s, err)
	}
	write("server:\n  url: https://Acron.Example.internal/\n")
	s, err := c.Server()
	if err != nil || !s.On() || !s.Secure() || s.Host != "acron.example.internal" || s.Origin() != "https://Acron.Example.internal" {
		t.Errorf("https: %+v (%v), %v", s, s.URL, err)
	}
	write("server:\n  url: http://10.0.0.5:7319\n")
	if s, err := c.Server(); err != nil || s.Secure() || s.Host != "10.0.0.5:7319" {
		t.Errorf("http: %+v, %v", s, err)
	}
	for _, bad := range []string{"acron.example.internal", "ftp://x", "https://x/acron", "https://u:p@x", "https://x?a=1", "https://"} {
		write("server:\n  url: " + bad + "\n")
		if _, err := c.Server(); err == nil {
			t.Errorf("server.url %q taken", bad)
		}
	}
}

func TestServerOIDC(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(c.FilePath(), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(c.Home, "google-secret"), []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const base = "server:\n  url: https://acron.example.internal\n  users: {write: [alice@example.com]}\n  oidc:\n"
	write(base + "    issuer: https://accounts.google.com/\n    client_id: abc.apps.googleusercontent.com\n    client_secret_file: google-secret\n    hosted_domain: Example.com\n")
	s, err := c.Server()
	if err != nil || s.OIDC == nil {
		t.Fatalf("%+v, %v", s, err)
	}
	if o := *s.OIDC; o.Issuer != "https://accounts.google.com" || o.ClientID != "abc.apps.googleusercontent.com" || o.ClientSecret != "s3cret" || o.HostedDomain != "example.com" {
		t.Errorf("%+v", o)
	}
	// The secret may come from the environment instead.
	t.Setenv("ACRON_OIDC_CLIENT_SECRET", "from-env")
	write(base + "    issuer: https://accounts.google.com\n    client_id: abc\n    hosted_domain: example.com\n")
	if s, err := c.Server(); err != nil || s.OIDC.ClientSecret != "from-env" {
		t.Errorf("secret from the environment: %+v, %v", s.OIDC, err)
	}
	t.Setenv("ACRON_OIDC_CLIENT_SECRET", "")
	for name, bad := range map[string]string{
		"no secret":                "    issuer: https://accounts.google.com\n    client_id: abc\n    hosted_domain: example.com\n",
		"no secret file":           "    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: nope\n    hosted_domain: example.com\n",
		"an http issuer":           "    issuer: http://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n    hosted_domain: example.com\n",
		"no client":                "    issuer: https://accounts.google.com\n    client_secret_file: google-secret\n    hosted_domain: example.com\n",
		"no domain":                "    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n",
		"a domain with an @":       "    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n    hosted_domain: a@example.com\n",
		"a domain and any account": "    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n    hosted_domain: example.com\n    any_account: true\n",
	} {
		write(base + bad)
		if _, err := c.Server(); err == nil {
			t.Errorf("%s: taken", name)
		}
	}

	// Any account: no domain, and each person by address.
	const anyOIDC = "  oidc:\n    issuer: https://accounts.google.com\n    client_id: abc\n    client_secret_file: google-secret\n    any_account: true\n"
	write("server:\n  url: https://acron.example.internal\n  users: {write: [alice@gmail.com], read: [bob@example.com]}\n  mcp: {write: [alice@gmail.com]}\n" + anyOIDC)
	if s, err := c.Server(); err != nil || s.OIDC == nil || s.OIDC.HostedDomain != "" || s.RoleOf("alice@gmail.com") != "write" {
		t.Errorf("any account: %+v, %v", s.OIDC, err)
	}
	for name, users := range map[string]string{
		"a domain of readers":        "  users: {read: [\"*@example.com\"]}\n",
		"a domain of writers":        "  users: {write: [\"*@gmail.com\"]}\n",
		"a domain of writers of MCP": "  users: {write: [alice@gmail.com]}\n  mcp: {write: [\"*@gmail.com\"]}\n",
	} {
		write("server:\n  url: https://acron.example.internal\n" + users + anyOIDC)
		if _, err := c.Server(); err == nil || !strings.Contains(err.Error(), "any_account") {
			t.Errorf("%s with any account: %v", name, err)
		}
	}
}

func TestServerUsers(t *testing.T) {
	c := &Config{Home: t.TempDir()}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(c.FilePath(), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`server:
  url: https://acron.example.internal
  alb:
    region: ap-northeast-1
    signer: arn:aws:elasticloadbalancing:ap-northeast-1:123456789012:loadbalancer/app/acron/abc
  users:
    write: [Alice@Example.com, bob@example.com]
    read: ["*@example.com", carol@partner.example]
  mcp:
    write: [alice@example.com]
`)
	s, err := c.Server()
	if err != nil || s.ALB == nil || s.ALB.Region != "ap-northeast-1" {
		t.Fatalf("%+v, %v", s, err)
	}
	for email, want := range map[string]string{
		"alice@example.com": "write", "ALICE@example.com": "write", "bob@example.com": "write",
		"dave@example.com": "read", "carol@partner.example": "read",
		"eve@other.example": "", "": "", "noat": "", "x@sub.example.com": "",
	} {
		if got := s.RoleOf(email); got != want {
			t.Errorf("RoleOf(%q) = %q, want %q", email, got, want)
		}
	}
	// Over MCP, only those of server.mcp.write may change; the others read.
	for email, want := range map[string]string{"alice@example.com": "write", "bob@example.com": "read", "dave@example.com": "read"} {
		if got := s.MCPRoleOf(email); got != want {
			t.Errorf("MCPRoleOf(%q) = %q, want %q", email, got, want)
		}
	}
	for _, bad := range []string{
		"server:\n  url: https://x\n  users:\n    read: [a@x]\n", // no alb nor oidc
		"server:\n  url: https://x\n  alb: {region: tokyo, signer: arn:aws:elasticloadbalancing:x}\n",
		"server:\n  url: https://x\n  alb: {region: ap-northeast-1, signer: abc}\n",
		"server:\n  url: https://x\n  alb: {region: ap-northeast-1, signer: arn:aws:elasticloadbalancing:x}\n  users: {read: [a*@x]}\n",
		"server:\n  url: https://x\n  alb: {region: ap-northeast-1, signer: arn:aws:elasticloadbalancing:x}\n  users: {write: [example.com]}\n",
	} {
		write(bad)
		if _, err := c.Server(); err == nil {
			t.Errorf("taken:\n%s", bad)
		}
	}
}
