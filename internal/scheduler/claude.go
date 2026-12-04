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

// maxDeniedCalls and maxDeniedArg bound what a run keeps of its denials:
// the calls, each once, and the argument of each, in runes.
const (
	maxDeniedCalls = 20
	maxDeniedArg   = 200
)

// deniedArgKeys are the inputs that tell what a call of a tool was for, in
// the words of the rules of allowed_tools: the command of Bash, the file of
// Read, Edit and Write, the URL of WebFetch, and so on.
var deniedArgKeys = []string{"command", "file_path", "notebook_path", "url", "query", "pattern", "path"}

// deniedCalls tells the calls of the permission denials, each once, in
// order, as Tool(argument) (Bash(git fetch origin)), the form of the rules
// of allowed_tools, or Tool alone when the input tells nothing: what a tool
// was denied for, which the name alone does not tell. The argument is on one
// line and cut to maxDeniedArg runes.
func (c *claudeResult) deniedCalls() []string {
	var out []string
	for _, d := range c.PermissionDenials {
		var obj struct {
			ToolName  string          `json:"tool_name"`
			ToolInput json.RawMessage `json:"tool_input"`
		}
		if json.Unmarshal(d, &obj) != nil || obj.ToolName == "" {
			continue // a denial with no tool, which deniedTools tells as unknown
		}
		call := obj.ToolName
		if arg := deniedArg(obj.ToolInput); arg != "" {
			call += "(" + arg + ")"
		}
		if !contains(out, call) {
			if len(out) == maxDeniedCalls {
				break
			}
			out = append(out, call)
		}
	}
	return out
}

// deniedArg is what an input of a tool was for: the first of deniedArgKeys
// it has, or else the whole input as JSON; "" for none.
func deniedArg(input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil || len(m) == 0 {
		return ""
	}
	arg := ""
	for _, k := range deniedArgKeys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			arg = v
			break
		}
	}
	if arg == "" {
		b, err := json.Marshal(m)
		if err != nil {
			return ""
		}
		arg = string(b)
	}
	arg = strings.Join(strings.Fields(arg), " ")
	if r := []rune(arg); len(r) > maxDeniedArg {
		arg = string(r[:maxDeniedArg]) + "…"
	}
	return arg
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
// result: its status, the kind of failure and the error to record. A tool
// denied fails the run only with onDenied store.OnDeniedFail; otherwise the
// run ends as claude says, which may have done the work another way or told
// that it could not (the denied calls are recorded on the run all the same).
func classify(c *claudeResult, onDenied string) (status, kind, msg string) {
	if denied := c.deniedTools(); len(denied) > 0 && onDenied == store.OnDeniedFail {
		if calls := c.deniedCalls(); len(calls) > 0 {
			denied = calls
		}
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
// and what the result tells, as classify does with onDenied. Without a
// result to read, the exit code decides, and what claude wrote goes to the
// log as it is.
func readResult(result *os.File, log io.Writer, run *store.Run, waitErr error, onDenied string) {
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
	run.DeniedCalls = c.deniedCalls()
	run.Status, run.ErrorKind, run.Error = classify(&c, onDenied)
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
