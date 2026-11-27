package store

import "slices"

// Input is what a run gives its process, as the job defined it when the run
// started: what a run again or a rerun does the same with. The groups, the
// retry and the notifications of the job are not part of it: they come from
// its definition now.
type Input struct {
	Kind            string   `json:"kind"`
	Prompt          string   `json:"prompt,omitempty"`
	Command         string   `json:"command,omitempty"`
	Workdir         string   `json:"workdir"`
	AllowedTools    []string `json:"allowed_tools,omitempty"`
	DisallowedTools []string `json:"disallowed_tools,omitempty"`
	Tools           []string `json:"tools"` // null for the default set, [] for none
	PermissionMode  string   `json:"permission_mode,omitempty"`
	Model           string   `json:"model,omitempty"`
	TimeoutSec      int      `json:"timeout_sec"`
}

// InputOf is the input a run of the job gets now.
func InputOf(j *Job) *Input {
	return &Input{
		Kind: j.Kind, Prompt: j.Prompt, Command: j.Command, Workdir: j.Workdir,
		AllowedTools: slices.Clone(j.AllowedTools), DisallowedTools: slices.Clone(j.DisallowedTools), Tools: slices.Clone(j.Tools),
		PermissionMode: j.PermissionMode, Model: j.Model, TimeoutSec: j.TimeoutSec,
	}
}

// With returns a copy of the job that runs with the input.
func (in *Input) With(j *Job) *Job {
	c := *j
	c.Kind, c.Prompt, c.Command, c.Workdir = in.Kind, in.Prompt, in.Command, in.Workdir
	c.AllowedTools, c.DisallowedTools, c.Tools = in.AllowedTools, in.DisallowedTools, in.Tools
	c.PermissionMode, c.Model, c.TimeoutSec = in.PermissionMode, in.Model, in.TimeoutSec
	return &c
}
