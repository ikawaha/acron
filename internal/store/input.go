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
	Sandbox         *Sandbox `json:"sandbox,omitempty"`

	// CheckCommand is the check of the job, if any. Items are what it
	// found for the run, which the job gets; a run with items does not
	// check again (a run again or a rerun of it).
	CheckCommand string `json:"check_command,omitempty"`
	Items        []Item `json:"items,omitempty"`
	// PerItem: the job runs a process for each item (Check.Mode per_item).
	PerItem bool `json:"per_item,omitempty"`
}

// WithItems returns a copy of the input that has only the items of the keys.
func (in *Input) WithItems(keys []string) *Input {
	c := *in
	c.Items = nil
	for _, it := range in.Items {
		for _, k := range keys {
			if it.Key == k {
				c.Items = append(c.Items, it)
				break
			}
		}
	}
	return &c
}

// ItemKeys returns the keys of the items.
func (in *Input) ItemKeys() []string {
	if in == nil {
		return nil
	}
	keys := make([]string, len(in.Items))
	for i, it := range in.Items {
		keys[i] = it.Key
	}
	return keys
}

// InputOf is the input a run of the job gets now.
func InputOf(j *Job) *Input {
	return &Input{
		Kind: j.Kind, Prompt: j.Prompt, Command: j.Command, Workdir: j.Workdir,
		AllowedTools: slices.Clone(j.AllowedTools), DisallowedTools: slices.Clone(j.DisallowedTools), Tools: slices.Clone(j.Tools),
		PermissionMode: j.PermissionMode, Model: j.Model, TimeoutSec: j.TimeoutSec,
		Sandbox:      j.Sandbox.Clone(),
		CheckCommand: checkCommand(j.Check),
		PerItem:      j.Check.PerItem(),
	}
}

func checkCommand(c *Check) string {
	if c == nil {
		return ""
	}
	return c.Command
}

// With returns a copy of the job that runs with the input.
func (in *Input) With(j *Job) *Job {
	c := *j
	c.Kind, c.Prompt, c.Command, c.Workdir = in.Kind, in.Prompt, in.Command, in.Workdir
	c.AllowedTools, c.DisallowedTools, c.Tools = in.AllowedTools, in.DisallowedTools, in.Tools
	c.PermissionMode, c.Model, c.TimeoutSec = in.PermissionMode, in.Model, in.TimeoutSec
	c.Sandbox = in.Sandbox
	return &c
}

// ItemList returns the items; none for a nil input.
func (in *Input) ItemList() []Item {
	if in == nil {
		return nil
	}
	return in.Items
}
