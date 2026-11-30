package store

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var (
	permissionModeRE = regexp.MustCompile(`^[A-Za-z]+$`)
	modelRE          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]*$`)
)

// ValidAgentArgs checks the settings a prompt job gives to claude as
// arguments: none may begin with - and be taken for another flag of claude.
// The tools go joined with commas, so a tool cannot have a comma either.
// The places and hosts of the sandbox are checked too.
// It is checked when a job is saved, and again right before claude starts,
// for the settings saved in the input of a run (a rerun, a retry).
func (j *Job) ValidAgentArgs() error {
	if j.PermissionMode != "" && !permissionModeRE.MatchString(j.PermissionMode) {
		return fmt.Errorf("permission_mode %q: give a mode of claude --permission-mode, such as default, acceptEdits or plan", j.PermissionMode)
	}
	if j.Model != "" && !modelRE.MatchString(j.Model) {
		return fmt.Errorf("model %q: give a model of claude --model, such as sonnet or claude-sonnet-5-5", j.Model)
	}
	for _, f := range []struct {
		name  string
		tools []string
	}{{"allowed_tools", j.AllowedTools}, {"disallowed_tools", j.DisallowedTools}, {"tools", j.Tools}} {
		for _, t := range f.tools {
			if t = strings.TrimSpace(t); t == "" || strings.HasPrefix(t, "-") || strings.ContainsFunc(t, func(r rune) bool { return r == ',' || unicode.IsControl(r) }) {
				return fmt.Errorf("%s %q: give a tool or a rule, such as Read or Bash(git log:*); it cannot be empty, begin with - or have a comma", f.name, t)
			}
		}
	}
	return j.Sandbox.Valid()
}
