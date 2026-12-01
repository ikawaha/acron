package service

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

func TestWarningsOf(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		mode  string
		want  []string // a part of each warning, in order
	}{
		{"narrow", []string{"Read", "Bash(gh pr view:*)", "Bash(git log:*)", "mcp__acron__list_jobs", "mcp__acron__get_log", "mcp__ebira__create_ai_note"}, "", nil},
		{"unrestricted Bash", []string{"Bash"}, "", []string{"unrestricted Bash"}},
		{"Bash with a wildcard first", []string{"Bash(* --help)"}, "", []string{"unrestricted Bash"}},
		{"shell", []string{"Bash(sh:*)"}, "", []string{"Bash(sh:*) in allowed_tools allows a shell"}},
		{"interpreter by path", []string{"Bash(/usr/bin/python3 -c:*)"}, "", []string{"Bash(/usr/bin/python3 -c:*) in"}},
		{"several wide ones", []string{"Bash(xargs:*)", "Bash(env *)", "Bash(gh api:*)", "Bash(gh:*)"}, "", []string{"Bash(xargs:*), Bash(env *), Bash(gh api:*), Bash(gh:*) in"}},
		{"gh pr is not wide", []string{"Bash(gh pr list:*)", "Bash(shellcheck:*)"}, "", nil},
		{"acron tools that write", []string{"mcp__acron__create_job", "mcp__acron__run_job", "mcp__acron__list_jobs"}, "", []string{"mcp__acron__create_job, mcp__acron__run_job in allowed_tools can change"}},
		{"the whole acron server", []string{"mcp__acron"}, "", []string{"mcp__acron in allowed_tools"}},
		{"acron wildcard", []string{"mcp__acron__*"}, "", []string{"mcp__acron__* in allowed_tools"}},
		{"auto", nil, "auto", []string{"permission_mode is auto"}},
		{"dontAsk denies what is not allowed", nil, "dontAsk", nil},
		{"acceptEdits", nil, "acceptEdits", []string{"permission_mode is acceptEdits"}},
		{"all", []string{"Bash", "Bash(bash:*)", "mcp__acron__update_job"}, "bypassPermissions",
			[]string{"unrestricted Bash", "Bash(bash:*)", "mcp__acron__update_job", "bypassPermissions"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := &store.Job{Kind: store.KindPrompt, AllowedTools: tt.tools, PermissionMode: tt.mode, Check: &store.Check{Dedupe: true}}
			got := warningsOf(j, "en")
			if len(got) != len(tt.want) {
				t.Fatalf("warnings %q, want %d", got, len(tt.want))
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("warning %d = %q, want %q in it", i, got[i], w)
				}
			}
			if ja := warningsOf(j, "ja"); len(ja) != len(got) {
				t.Errorf("ja: %q", ja)
			}
		})
	}
	t.Run("sandbox", func(t *testing.T) {
		check := &store.Check{Dedupe: true}
		// On Windows, a job with a sandbox is told first that its runs
		// fail; the rest are the same as elsewhere.
		warningsOf := func(j *store.Job, lang string) []string {
			w := warningsOf(j, lang)
			if j.Sandbox == nil || runtime.GOOS != "windows" {
				return w
			}
			if len(w) == 0 || !strings.Contains(w[0], map[string]string{"en": "no sandbox on Windows", "ja": "Windows では"}[lang]) {
				t.Errorf("no warning of Windows: %q", w)
				return w
			}
			return w[1:]
		}
		// Without a sandbox, the warnings of commands tell of it.
		w := warningsOf(&store.Job{Kind: store.KindPrompt, AllowedTools: []string{"Bash", "Bash(sh:*)"}, Check: check}, "en")
		if len(w) != 2 || !strings.Contains(w[0], "run them in a sandbox") || !strings.Contains(w[1], "run them in a sandbox") {
			t.Errorf("no sandbox: %q", w)
		}
		// With one, they do not, but they still warn: the commands may
		// change the workdir and use the hosts of network.
		sb := &store.Sandbox{}
		w = warningsOf(&store.Job{Kind: store.KindPrompt, AllowedTools: []string{"Bash", "Bash(sh:*)"}, Check: check, Sandbox: sb}, "en")
		if len(w) != 2 || strings.Contains(strings.Join(w, " "), "sandbox") {
			t.Errorf("sandbox: %q", w)
		}
		// allow_bash lets any command run, as unrestricted Bash does.
		sb.AllowBash = true
		w = warningsOf(&store.Job{Kind: store.KindPrompt, Check: check, Sandbox: sb}, "en")
		if len(w) != 1 || !strings.Contains(w[0], "allow_bash") {
			t.Errorf("allow_bash: %q", w)
		}
		if ja := warningsOf(&store.Job{Kind: store.KindPrompt, Check: check, Sandbox: sb}, "ja"); len(ja) != 1 || !strings.Contains(ja[0], "allow_bash") {
			t.Errorf("allow_bash ja: %q", ja)
		}
		// Told once with unrestricted Bash, which says it already.
		w = warningsOf(&store.Job{Kind: store.KindPrompt, AllowedTools: []string{"Bash"}, Check: check, Sandbox: sb}, "en")
		if len(w) != 1 || !strings.Contains(w[0], "unrestricted Bash") {
			t.Errorf("allow_bash and Bash: %q", w)
		}
		// The sandbox does not hold the tools that bypassPermissions lets
		// write anywhere, with a check or not.
		w = warningsOf(&store.Job{Kind: store.KindPrompt, PermissionMode: "bypassPermissions", Sandbox: &store.Sandbox{}}, "en")
		if len(w) != 1 || !strings.Contains(w[0], "bypassPermissions") {
			t.Errorf("bypassPermissions: %q", w)
		}
	})
	// Without a check, the job takes no data from outside.
	if w := warningsOf(&store.Job{Kind: store.KindPrompt, AllowedTools: []string{"Bash(sh:*)"}}, "en"); w != nil {
		t.Errorf("no check: %q", w)
	}
}

func TestGroupWarnings(t *testing.T) {
	groups := map[string]*store.Group{"api": {Name: "api", MaxConcurrent: 2}}
	for _, tc := range []struct {
		name   string
		groups []string
		weight int
		want   []string
	}{
		{"fits", []string{"api"}, 2, nil},
		{"no groups", nil, 5, nil},
		{"not defined", []string{"api", "nope"}, 1, []string{"group nope is not defined: the job does not start until ~/.acron/groups/nope.yaml defines it"}},
		{"too heavy", []string{"api"}, 3, []string{"the job takes 3 slots, but group api has 2: the job does not start until its weight or max_concurrent of the group changes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &store.Job{Groups: tc.groups, Weight: tc.weight}
			if got := groupWarnings(j, groups, "en"); !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if ja := groupWarnings(j, groups, "ja"); len(ja) != len(tc.want) {
				t.Errorf("ja = %q", ja)
			}
		})
	}
}

// A job that tells of each run is warned when it runs often.
func TestNotifyOnWarning(t *testing.T) {
	for sched, want := range map[string]bool{"every 2m": true, "every 1h": false, "daily 09:00": false} {
		j := &store.Job{Kind: store.KindCommand, Schedule: schedule.MustParse(sched), NotifyOn: []string{store.EventFinished}}
		w := warningsOf(j, "en")
		if got := len(w) == 1 && strings.Contains(w[0], "notify_on"); got != want {
			t.Errorf("%s: %q", sched, w)
		}
	}
	j := &store.Job{Kind: store.KindCommand, Schedule: schedule.MustParse("every 2m")}
	if w := warningsOf(j, "en"); w != nil {
		t.Errorf("no notify_on: %q", w)
	}
	j.NotifyOn = []string{store.EventStarted}
	if w := warningsOf(j, "ja"); len(w) != 1 || !strings.Contains(w[0], "2 分ほどごと") {
		t.Errorf("ja: %q", w)
	}
}
