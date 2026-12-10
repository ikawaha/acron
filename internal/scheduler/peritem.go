package scheduler

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// itemProgress is how far a run of a process for each item went: which item
// runs or runs next, and what the items before it did. Under supervisors, it
// is kept beside the log of the run (progressPath) before and after each
// item, so that a daemon started again takes the run back from where it
// was (see Runner.Left and Runner.Await).
type itemProgress struct {
	V int `json:"v"`
	// Next is the item whose process runs, or runs next; Running, that its
	// process was started, under a supervisor whose files tell of it.
	Next    int  `json:"next"`
	Running bool `json:"running,omitempty"`
	// What the items before Next did.
	Done       []string   `json:"done,omitempty"`
	Failed     []string   `json:"failed,omitempty"`
	Failures   []string   `json:"failures,omitempty"` // "key: the first line of its error", of the failed ones
	Kinds      []string   `json:"kinds,omitempty"`    // the kinds of their errors, "" for none known
	Denied     []string   `json:"denied,omitempty"`
	Calls      []string   `json:"calls,omitempty"`
	CostUSD    *float64   `json:"cost_usd,omitempty"`
	Turns      int        `json:"turns,omitempty"`
	FailedCode *int       `json:"failed_code,omitempty"` // the exit code of the last item that failed
	LastCode   *int       `json:"last_code,omitempty"`   // the exit code of the last item
	LastEnd    *time.Time `json:"last_end,omitempty"`    // when the last item ended
	// The calls of tools of the items before Next, those that failed, and
	// the first of those.
	ToolCalls       int               `json:"tool_calls,omitempty"`
	FailedToolCalls int               `json:"failed_tool_calls,omitempty"`
	ToolErrors      []store.ToolError `json:"tool_errors,omitempty"`
}

// progressVersion is the version of the format of an itemProgress.
const progressVersion = 1

// progressPath is the file of the progress of the run whose log is log.
func progressPath(log string) string { return strings.TrimSuffix(log, ".log") + ".items.json" }

func writeProgress(log string, p *itemProgress) error {
	p.V = progressVersion
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := progressPath(log) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, progressPath(log))
}

func readProgress(log string) (*itemProgress, error) {
	b, err := os.ReadFile(progressPath(log))
	if err != nil {
		return nil, err
	}
	var p itemProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", progressPath(log), err)
	}
	return &p, nil
}

// add takes what the process of item it did, sub, into the progress.
func (p *itemProgress) add(it store.Item, sub *store.Run) {
	if sub.CostUSD != nil {
		cost := *sub.CostUSD
		if p.CostUSD != nil {
			cost += *p.CostUSD
		}
		p.CostUSD = &cost
	}
	p.Turns += sub.Turns
	p.ToolCalls += sub.ToolCalls
	p.FailedToolCalls += sub.FailedToolCalls
	for _, e := range sub.ToolErrors {
		if len(p.ToolErrors) == maxToolErrors {
			break
		}
		e.Item = it.Key
		p.ToolErrors = append(p.ToolErrors, e)
	}
	p.Denied = append(p.Denied, sub.DeniedTools...)
	p.Calls = append(p.Calls, sub.DeniedCalls...)
	p.LastCode, p.LastEnd = sub.ExitCode, sub.FinishedAt
	if sub.Status == store.StatusSuccess {
		p.Done = append(p.Done, it.Key)
		return
	}
	p.Failed = append(p.Failed, it.Key)
	p.Failures = append(p.Failures, it.Key+": "+firstLine(sub.Error))
	p.FailedCode = sub.ExitCode
	kind := sub.ErrorKind
	if sub.Status == store.StatusDenied {
		kind = store.ErrorConfig
	}
	if !slices.Contains(p.Kinds, kind) {
		p.Kinds = append(p.Kinds, kind)
	}
}

// stopped fills in run, stopped at the process of an item, sub (stopped or
// aborted): the items not run yet are neither done nor failed.
func (p *itemProgress) stopped(run, sub *store.Run) {
	p.fillUsage(run)
	run.Status, run.Error, run.ExitCode, run.FinishedAt = sub.Status, sub.Error, sub.ExitCode, sub.FinishedAt
}

// settle fills in run once all its n items ran: a success when all
// succeeded; otherwise failed, with the items that did in FailedItems.
func (p *itemProgress) settle(run *store.Run, n int) {
	p.fillUsage(run)
	run.ExitCode, run.FinishedAt = p.LastCode, p.LastEnd
	if len(p.Failed) == 0 {
		run.Status, run.Error = store.StatusSuccess, ""
		return
	}
	run.Status, run.ExitCode = store.StatusFailed, p.FailedCode
	run.Error = fmt.Sprintf("%d of %d items failed: %s", len(p.Failed), n, strings.Join(p.Failures, "; "))
	// The failures say whether a run again may fix them: only when none may
	// is the run one that may not.
	kinds := map[string]bool{}
	for _, k := range p.Kinds {
		kinds[k] = true
	}
	switch {
	case len(kinds) == 1 && kinds[store.ErrorConfig]:
		run.ErrorKind = store.ErrorConfig
	case len(kinds) == 1 && kinds[store.ErrorPermanent]:
		run.ErrorKind = store.ErrorPermanent
	case !kinds[""] && !kinds[store.ErrorTransient]:
		run.ErrorKind = store.ErrorPermanent
	}
}

// fillUsage gives run what all its items took and were denied, and the
// items done and failed.
func (p *itemProgress) fillUsage(run *store.Run) {
	run.CostUSD, run.Turns = p.CostUSD, p.Turns
	run.ToolCalls, run.FailedToolCalls, run.ToolErrors = p.ToolCalls, p.FailedToolCalls, p.ToolErrors
	run.DoneItems, run.FailedItems = p.Done, p.Failed
	run.DeniedTools, run.DeniedCalls = uniq(p.Denied), firstN(uniq(p.Calls), maxDeniedCalls)
}
