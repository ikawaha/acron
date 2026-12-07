package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name, result      string
		onDenied          string
		status, kind, msg string
	}{
		{"success", `{"is_error":false,"subtype":"success","terminal_reason":"completed","result":"done"}`, "",
			store.StatusSuccess, "", ""},
		{"denied", `{"is_error":false,"terminal_reason":"completed","result":"could not","permission_denials":[{"tool_name":"Bash","tool_use_id":"x"},{"tool_name":"Edit"},{"tool_name":"Bash"}]}`, store.OnDeniedFail,
			store.StatusDenied, store.ErrorConfig, "denied: Bash, Edit"},
		{"denied calls", `{"is_error":false,"terminal_reason":"completed","result":"could not","permission_denials":[{"tool_name":"Bash","tool_use_id":"x","tool_input":{"command":"git fetch origin","description":"Fetch"}},{"tool_name":"Edit","tool_input":{"file_path":"/w/a.go","old_string":"x"}}]}`, store.OnDeniedFail,
			store.StatusDenied, store.ErrorConfig, "denied: Bash(git fetch origin), Edit(/w/a.go)"},
		// By default, a denied tool does not fail a run that claude ended
		// well: it may have done the work another way, or told it could not.
		{"denied, warn", `{"is_error":false,"terminal_reason":"completed","result":"used another way","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"git fetch origin"}}]}`, "",
			store.StatusSuccess, "", ""},
		{"denied, warn written", `{"is_error":false,"terminal_reason":"completed","result":"used another way","permission_denials":[{"tool_name":"Bash"}]}`, store.OnDeniedWarn,
			store.StatusSuccess, "", ""},
		// A run that failed otherwise fails as it says, denials or not.
		{"denied and max turns", `{"is_error":true,"terminal_reason":"max_turns","errors":["Reached maximum number of turns"],"permission_denials":[{"tool_name":"Bash"}]}`, "",
			store.StatusFailed, store.ErrorConfig, "max_turns: Reached maximum number of turns"},
		{"max turns", `{"is_error":true,"subtype":"error_max_turns","terminal_reason":"max_turns","errors":["Reached maximum number of turns"]}`, "",
			store.StatusFailed, store.ErrorConfig, "max_turns: Reached maximum number of turns"},
		{"budget", `{"is_error":true,"terminal_reason":"budget_exhausted","errors":["Reached maximum budget"]}`, "",
			store.StatusFailed, store.ErrorConfig, "budget_exhausted: Reached maximum budget"},
		{"overloaded", `{"is_error":true,"subtype":"success","terminal_reason":"api_error","api_error_status":529,"result":"API Error: Overloaded"}`, "",
			store.StatusFailed, store.ErrorTransient, "api_error: API Error: Overloaded"},
		{"no model", `{"is_error":true,"terminal_reason":"api_error","api_error_status":404,"result":"There's an issue with the selected model"}`, "",
			store.StatusFailed, store.ErrorPermanent, "api_error: There's an issue with the selected model"},
		{"not logged in", `{"is_error":true,"terminal_reason":"api_error","api_error_status":null,"result":"Not logged in · Please run /login"}`, "",
			store.StatusFailed, store.ErrorPermanent, "api_error: Not logged in · Please run /login"},
		{"network", `{"is_error":true,"terminal_reason":"api_error","api_error_status":null,"result":"API Error: Connection refused"}`, "",
			store.StatusFailed, store.ErrorTransient, "api_error: API Error: Connection refused"},
		{"other error", `{"is_error":true,"terminal_reason":"something_new","result":"oops\nmore"}`, "",
			store.StatusFailed, store.ErrorPermanent, "something_new: oops"},
	} {
		var r claudeResult
		if err := json.Unmarshal([]byte(c.result), &r); err != nil {
			t.Fatal(err)
		}
		status, kind, msg := classify(&r, c.onDenied)
		if status != c.status || kind != c.kind || msg != c.msg {
			t.Errorf("%s: got %s, %q, %q; want %s, %q, %q", c.name, status, kind, msg, c.status, c.kind, c.msg)
		}
	}
}

// fakeClaude installs a claude that records its arguments and stdin, prints
// the file result and exits with code.
func fakeClaude(t *testing.T, result string, code string) (bin, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	resFile := filepath.Join(dir, "result")
	if err := os.WriteFile(resFile, []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '[%s]\\n' \"$a\"; done > " + argsFile + "\ncat > /dev/null\necho 'a warning' >&2\ncat " + resFile + "\nexit " + code + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile
}

func TestRunPrompt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	for name, supervisor := range supervisors() {
		t.Run(name, func(t *testing.T) { testRunPrompt(t, supervisor) })
	}
}

func testRunPrompt(t *testing.T, supervisor string) {
	job := func(t *testing.T) *store.Job {
		return &store.Job{ID: 1, Name: "p", Schedule: schedule.MustParse("daily 09:00"), Kind: store.KindPrompt, Prompt: "hi",
			Workdir: t.TempDir(), TimeoutSec: 60}
	}
	run := func(t *testing.T, j *store.Job, result, code string) (*store.Run, string, string) {
		t.Helper()
		bin, argsFile := fakeClaude(t, result, code)
		r := &Runner{LogDir: t.TempDir(), ClaudeBin: bin, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Supervisor: supervisor}
		rn := &store.Run{ID: 7, JobID: j.ID}
		r.Run(context.Background(), j, rn, nil)
		log, _ := os.ReadFile(rn.LogPath)
		args, _ := os.ReadFile(argsFile)
		return rn, string(log), string(args)
	}

	t.Run("success", func(t *testing.T) {
		j := job(t)
		j.AllowedTools = []string{"Read"}
		j.DisallowedTools = []string{"Bash", "Edit"}
		j.Tools = []string{} // none
		rn, log, args := run(t, j, `{"is_error":false,"terminal_reason":"completed","result":"the answer","num_turns":3,"total_cost_usd":0.25}`, "0")
		if rn.Status != store.StatusSuccess || rn.Turns != 3 || rn.CostUSD == nil || *rn.CostUSD != 0.25 || rn.Error != "" {
			t.Errorf("run = %+v", rn)
		}
		if log != "a warning\nthe answer\n" {
			t.Errorf("log = %q", log)
		}
		for _, want := range []string{"[-p]\n[--output-format]\n[json]\n", "[--allowedTools]\n[Read]\n", "[--disallowedTools]\n[Bash,Edit]\n", "[--tools]\n[]\n"} {
			if !strings.Contains(args, want) {
				t.Errorf("args lack %q:\n%s", want, args)
			}
		}
		if b, err := os.ReadFile(ResultPath(rn.LogPath)); err != nil || !strings.Contains(string(b), `"the answer"`) {
			t.Errorf("result file: %s, %v", b, err)
		}
	})

	t.Run("default tools", func(t *testing.T) {
		_, _, args := run(t, job(t), `{"terminal_reason":"completed","result":"ok"}`, "0")
		if strings.Contains(args, "--tools") || strings.Contains(args, "--disallowedTools") {
			t.Errorf("args = %s", args)
		}
	})

	t.Run("sandbox", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			j := job(t)
			j.Sandbox = &store.Sandbox{}
			rn, _, _ := run(t, j, `{"terminal_reason":"completed","result":"ok"}`, "0")
			if rn.Status != store.StatusFailed || !strings.Contains(rn.Error, "Windows") {
				t.Errorf("run = %+v", rn)
			}
			return
		}
		home, err := os.UserHomeDir()
		if err != nil {
			t.Skip(err)
		}
		data, claudeDir := filepath.Join(t.TempDir(), "acron"), filepath.Join(t.TempDir(), "claude")
		t.Setenv("ACRON_HOME", data)
		t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
		j := job(t)
		j.Sandbox = &store.Sandbox{Read: []string{"~/.gitconfig"}, Write: []string{"out"}, Network: []string{"api.github.com"}}
		rn, _, args := run(t, j, `{"terminal_reason":"completed","result":"ok"}`, "0")
		if rn.Status != store.StatusSuccess {
			t.Fatalf("run = %+v", rn)
		}
		if !strings.Contains(args, "[--setting-sources]\n[user]\n") {
			t.Errorf("args do not keep to the settings of the user:\n%s", args)
		}
		i := strings.Index(args, "[--settings]\n[")
		if i < 0 {
			t.Fatalf("args lack --settings:\n%s", args)
		}
		settings := args[i+len("[--settings]\n["):]
		settings = settings[:strings.Index(settings, "]\n")]
		var got struct {
			Sandbox struct {
				Enabled, AllowUnsandboxedCommands, FailIfUnavailable bool
				Filesystem                                           struct{ DenyRead, DenyWrite, AllowRead []string }
				Network                                              struct{ AllowedDomains []string }
			}
		}
		if err := json.Unmarshal([]byte(settings), &got); err != nil {
			t.Fatalf("settings %s: %v", settings, err)
		}
		sb := got.Sandbox
		// The places denied: those with links (/var is /private/var on
		// macOS) are denied with them resolved too, which the lists may
		// hold besides.
		holds := func(list []string, places ...string) bool {
			for _, p := range places {
				if !slices.Contains(list, p) {
					return false
				}
			}
			return true
		}
		guard := []string{data, filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json"), claudeDir}
		if !holds(sb.Filesystem.DenyRead, append(guard, home)...) || slices.Contains(sb.Filesystem.DenyWrite, home) || !holds(sb.Filesystem.DenyWrite, guard...) {
			t.Errorf("denied: %s", settings)
		}
		if !sb.Enabled || sb.AllowUnsandboxedCommands || !sb.FailIfUnavailable ||
			!slices.Equal(sb.Filesystem.AllowRead, []string{j.Workdir, filepath.Join(home, ".gitconfig"), filepath.Join(j.Workdir, "out")}) ||
			!slices.Equal(sb.Network.AllowedDomains, []string{"api.github.com"}) {
			t.Errorf("settings = %s", settings)
		}

		// A rerun of an input with a sandbox that is not valid does not start.
		j.Sandbox = &store.Sandbox{Network: []string{"--x"}}
		if rn, _, _ := run(t, j, `{"terminal_reason":"completed","result":"ok"}`, "0"); rn.Status != store.StatusFailed || !strings.Contains(rn.Error, "sandbox.network") {
			t.Errorf("run = %+v", rn)
		}
		// Nor one that opens the data of acron, saved before the check.
		j.Sandbox = &store.Sandbox{Write: []string{filepath.Join(data, "jobs")}}
		if rn, _, _ := run(t, j, `{"terminal_reason":"completed","result":"ok"}`, "0"); rn.Status != store.StatusFailed || !strings.Contains(rn.Error, data) {
			t.Errorf("run = %+v", rn)
		}
	})

	// By default, a run with a tool denied ends as claude says, with the
	// denied calls recorded.
	t.Run("denied, warn", func(t *testing.T) {
		rn, _, _ := run(t, job(t), `{"is_error":false,"terminal_reason":"completed","result":"did it another way","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"git fetch origin"}}]}`, "0")
		if rn.Status != store.StatusSuccess || rn.ErrorKind != "" || rn.Error != "" || strings.Join(rn.DeniedTools, ",") != "Bash" || strings.Join(rn.DeniedCalls, ",") != "Bash(git fetch origin)" {
			t.Errorf("run = %+v", rn)
		}
	})

	failing := func(t *testing.T) *store.Job {
		j := job(t)
		j.OnDenied = store.OnDeniedFail
		return j
	}
	t.Run("denied", func(t *testing.T) {
		rn, _, _ := run(t, failing(t), `{"is_error":false,"terminal_reason":"completed","result":"could not","permission_denials":[{"tool_name":"Bash"}]}`, "0")
		if rn.Status != store.StatusDenied || rn.ErrorKind != store.ErrorConfig || rn.Error != "denied: Bash" || strings.Join(rn.DeniedTools, ",") != "Bash" || len(rn.DeniedCalls) != 1 || rn.DeniedCalls[0] != "Bash" {
			t.Errorf("run = %+v", rn)
		}
	})

	// The calls denied tell what Bash was denied for, each once.
	t.Run("denied calls", func(t *testing.T) {
		rn, _, _ := run(t, failing(t), `{"is_error":false,"terminal_reason":"completed","result":"could not","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"git fetch origin"}},{"tool_name":"Bash","tool_input":{"command":"git fetch origin"}}]}`, "0")
		if rn.Status != store.StatusDenied || rn.Error != "denied: Bash(git fetch origin)" || strings.Join(rn.DeniedTools, ",") != "Bash" || strings.Join(rn.DeniedCalls, ",") != "Bash(git fetch origin)" {
			t.Errorf("run = %+v", rn)
		}
	})

	t.Run("api error", func(t *testing.T) {
		rn, log, _ := run(t, job(t), `{"is_error":true,"terminal_reason":"api_error","api_error_status":529,"result":"API Error: Overloaded"}`, "1")
		if rn.Status != store.StatusFailed || rn.ErrorKind != store.ErrorTransient || *rn.ExitCode != 1 {
			t.Errorf("run = %+v", rn)
		}
		if !strings.Contains(log, "API Error: Overloaded") {
			t.Errorf("log = %q", log)
		}
	})

	t.Run("no JSON", func(t *testing.T) {
		rn, log, _ := run(t, job(t), "error: unknown option '--tools'\n", "1")
		if rn.Status != store.StatusFailed || rn.ErrorKind != "" || !strings.Contains(log, "unknown option") {
			t.Errorf("run = %+v, log = %q", rn, log)
		}
		rn, _, _ = run(t, job(t), "plain text\n", "0")
		if rn.Status != store.StatusSuccess {
			t.Errorf("plain text, exit 0: %+v", rn)
		}
	})

	t.Run("pruned with its result", func(t *testing.T) {
		rn, _, _ := run(t, job(t), `{"terminal_reason":"completed","result":"ok"}`, "0")
		r := &Runner{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		r.RemoveLogs([]string{rn.LogPath})
		for _, p := range []string{rn.LogPath, ResultPath(rn.LogPath)} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("%s left: %v", p, err)
			}
		}
	})
}

// A result larger than maxResultBytes is not read: the run fails, and what
// claude wrote goes to the log as it is.
func TestResultTooLarge(t *testing.T) {
	dir := t.TempDir()
	result, err := os.Create(filepath.Join(dir, "result"))
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	big := `{"is_error":false,"result":"` + strings.Repeat("x", maxResultBytes) + `"}`
	if _, err := result.WriteString(big); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	run := &store.Run{}
	readResult(result, &log, run, nil, "")
	if run.Status != store.StatusFailed || !strings.Contains(run.Error, "larger than 16 MiB") {
		t.Errorf("run: %s %q", run.Status, run.Error)
	}
	if log.Len() != len(big) {
		t.Errorf("log has %d bytes, want %d", log.Len(), len(big))
	}
}

func TestDeniedCalls(t *testing.T) {
	long := strings.Repeat("あ", maxDeniedArg+10)
	var many []string
	for i := range maxDeniedCalls + 5 {
		many = append(many, fmt.Sprintf(`{"tool_name":"Bash","tool_input":{"command":"echo %d"}}`, i))
	}
	for _, c := range []struct {
		name, denials string
		want          []string
	}{
		{"command", `[{"tool_name":"Bash","tool_input":{"command":"git fetch origin","description":"Fetch"}}]`, []string{"Bash(git fetch origin)"}},
		{"file", `[{"tool_name":"Write","tool_input":{"file_path":"/w/out.md","content":"secret"}}]`, []string{"Write(/w/out.md)"}},
		{"url", `[{"tool_name":"WebFetch","tool_input":{"url":"https://example.com","prompt":"read"}}]`, []string{"WebFetch(https://example.com)"}},
		{"other input", `[{"tool_name":"mcp__x__send","tool_input":{"to":"a","n":1}}]`, []string{`mcp__x__send({"n":1,"to":"a"})`}},
		{"no input", `[{"tool_name":"Bash"},{"tool_name":"Edit","tool_input":{}}]`, []string{"Bash", "Edit"}},
		{"one line", `[{"tool_name":"Bash","tool_input":{"command":"git fetch\n  origin"}}]`, []string{"Bash(git fetch origin)"}},
		{"long", `[{"tool_name":"Bash","tool_input":{"command":"` + long + `"}}]`, []string{"Bash(" + long[:len("あ")*maxDeniedArg] + "…)"}},
		{"no tool", `["Bash",{"tool_input":{"command":"ls"}}]`, nil},
		{"many", "[" + strings.Join(many, ",") + "]", nil},
	} {
		var r claudeResult
		if err := json.Unmarshal([]byte(`{"permission_denials":`+c.denials+`}`), &r); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := r.deniedCalls()
		if c.name == "many" {
			if len(got) != maxDeniedCalls || got[0] != "Bash(echo 0)" {
				t.Errorf("many: got %d calls, first %q", len(got), got[0])
			}
			continue
		}
		if strings.Join(got, "\x00") != strings.Join(c.want, "\x00") {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
