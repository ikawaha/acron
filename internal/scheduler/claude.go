package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ikawaha/acron/internal/store"
)

// ResultPath is where the result of a prompt run (the JSON of claude -p) is
// kept, beside its log.
func ResultPath(logPath string) string {
	return strings.TrimSuffix(logPath, ".log") + ".json"
}

// claudeResult is what acron reads of the result of claude -p
// --output-format json.
type claudeResult struct {
	IsError           bool              `json:"is_error"`
	TerminalReason    string            `json:"terminal_reason"`
	APIErrorStatus    *int              `json:"api_error_status"`
	Result            string            `json:"result"`
	NumTurns          int               `json:"num_turns"`
	TotalCostUSD      *float64          `json:"total_cost_usd"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	Errors            []string          `json:"errors"`
}

// deniedTools tells the tools of the permission denials, each once, in order.
func (c *claudeResult) deniedTools() []string {
	var out []string
	for _, d := range c.PermissionDenials {
		var name string
		var obj struct {
			ToolName string `json:"tool_name"`
		}
		if json.Unmarshal(d, &obj) == nil && obj.ToolName != "" {
			name = obj.ToolName
		} else if json.Unmarshal(d, &name) != nil || name == "" {
			name = "unknown"
		}
		if !contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// notLoggedIn is how claude -p tells that it has no account to use, in its
// result; the API gives no status for it. The text may change with Claude
// Code, so it is matched in this one place.
const notLoggedIn = "Not logged in"

// transientStatus are the API statuses worth trying again.
var transientStatus = map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true, 529: true}

// classify decides the status of a prompt run that ended by itself from its
// result: its status, the kind of failure and the error to record.
func classify(c *claudeResult) (status, kind, msg string) {
	if denied := c.deniedTools(); len(denied) > 0 {
		return store.StatusDenied, store.ErrorConfig, "denied: " + strings.Join(denied, ", ")
	}
	if !c.IsError && (c.TerminalReason == "completed" || c.TerminalReason == "") {
		return store.StatusSuccess, "", ""
	}
	msg = firstLine(c.Result)
	if msg == "" && len(c.Errors) > 0 {
		msg = firstLine(c.Errors[0])
	}
	switch c.TerminalReason {
	case "max_turns", "budget_exhausted":
		kind = store.ErrorConfig
	case "api_error":
		switch {
		case c.APIErrorStatus != nil && transientStatus[*c.APIErrorStatus]:
			kind = store.ErrorTransient
		case c.APIErrorStatus != nil:
			kind = store.ErrorPermanent
		case strings.Contains(c.Result, notLoggedIn):
			kind = store.ErrorPermanent
		default: // no status: the network, mostly
			kind = store.ErrorTransient
		}
	default:
		kind = store.ErrorPermanent
	}
	if c.TerminalReason != "" {
		msg = fmt.Sprintf("%s: %s", c.TerminalReason, msg)
	}
	return store.StatusFailed, kind, strings.TrimSuffix(msg, ": ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const max = 300
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

// readResult reads the result of a prompt run that ended by itself (waitErr
// from the process), writes its answer to the log, and fills in the status
// and what the result tells. Without a result to read, the exit code
// decides, and what claude wrote goes to the log as it is.
func readResult(result *os.File, log io.Writer, run *store.Run, waitErr error) {
	b, err := readAll(result)
	if errors.Is(err, errResultTooLarge) {
		copyRaw(result, log)
		run.Status, run.Error = store.StatusFailed, err.Error()
		return
	}
	var c claudeResult
	if err != nil || json.Unmarshal(b, &c) != nil {
		log.Write(b)
		run.Status, run.Error = store.StatusSuccess, ""
		if waitErr != nil {
			run.Status, run.Error = store.StatusFailed, waitErr.Error()
		}
		return
	}
	if c.Result != "" {
		fmt.Fprintln(log, strings.TrimRight(c.Result, "\n"))
	}
	run.CostUSD = c.TotalCostUSD
	run.Turns = c.NumTurns
	run.DeniedTools = c.deniedTools()
	run.Status, run.ErrorKind, run.Error = classify(&c)
	if run.Status == store.StatusSuccess && waitErr != nil {
		// The result says it went well, but claude did not exit 0.
		run.Status, run.ErrorKind, run.Error = store.StatusFailed, "", waitErr.Error()
	}
}

// copyRaw writes to the log what a prompt run wrote on stdout, as it is.
func copyRaw(result *os.File, log io.Writer) {
	if _, err := result.Seek(0, io.SeekStart); err == nil {
		io.Copy(log, result)
	}
}

// maxResultBytes is the largest result of claude -p that acron reads.
const maxResultBytes = 16 << 20

var errResultTooLarge = fmt.Errorf("the result of claude is larger than %d MiB; it is in the log as it is", maxResultBytes>>20)

// readAll reads the result, up to maxResultBytes.
func readAll(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxResultBytes+1))
	if err == nil && len(b) > maxResultBytes {
		return nil, errResultTooLarge
	}
	return b, err
}
