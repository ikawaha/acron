package scheduler

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// ResultPath is where the output of claude -p of a prompt run is kept,
// beside its log: the stream of the messages of its session, a JSON object
// a line (--output-format stream-json), the last of them its result.
func ResultPath(logPath string) string {
	return strings.TrimSuffix(logPath, ".log") + ".jsonl"
}

// legacyResultPath is where acron kept the result of claude -p before it
// read the stream (--output-format json): a run taken back from a daemon of
// then writes it there, and the runs of then that are pruned have it.
func legacyResultPath(logPath string) string {
	return strings.TrimSuffix(logPath, ".log") + ".json"
}

// claudeResult is what acron reads of the result of claude -p: the last
// line of its stream, of type result (the whole output of --output-format
// json, which is that line alone).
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

// maxDeniedCalls and maxCallArg bound what a run keeps of its denials: the
// calls, each once, and the argument of each, in runes, as of the calls
// that failed.
const (
	maxDeniedCalls = 20
	maxCallArg     = 200
)

// callArgKeys are the inputs that tell what a call of a tool was for, in
// the words of the rules of allowed_tools: the command of Bash, the file of
// Read, Edit and Write, the URL of WebFetch, and so on.
var callArgKeys = []string{"command", "file_path", "notebook_path", "url", "query", "pattern", "path"}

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
		call := toolCall(obj.ToolName, obj.ToolInput)
		if !contains(out, call) {
			if len(out) == maxDeniedCalls {
				break
			}
			out = append(out, call)
		}
	}
	return out
}

// toolCall tells a call of tool with input as Tool(argument), the form of
// the rules of allowed_tools, or Tool alone when the input tells nothing.
func toolCall(tool string, input json.RawMessage) string {
	if arg := callArg(input); arg != "" {
		return tool + "(" + arg + ")"
	}
	return tool
}

// callArg is what an input of a tool was for: the first of callArgKeys it
// has, or else the whole input as JSON; "" for none. It is on one line, cut
// to maxCallArg runes.
func callArg(input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil || len(m) == 0 {
		return ""
	}
	arg := ""
	for _, k := range callArgKeys {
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
	return oneLine(arg, maxCallArg)
}

// oneLine puts s on one line, its spaces and line breaks made one space,
// and cuts it to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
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

// stream is what acron reads of the output of claude -p --output-format
// stream-json: the tools the session called, those of them that failed,
// and its result.
type stream struct {
	result *claudeResult // the last line, of type result; nil when there is none
	calls  int           // the calls of tools
	failed int           // the calls that failed, all of them
	errors []store.ToolError
	// cut tells that the output was larger than the limit of the log, which
	// kept its beginning and its end: the calls between are not counted.
	cut bool
}

// maxToolErrors is how many of the calls that failed a run keeps, the
// first of them; Run.FailedToolCalls counts them all.
const maxToolErrors = 50

// maxToolError is how long the error of a call that failed is kept, in
// runes.
const maxToolError = 300

// maxLine is the longest line of the stream that acron reads: a longer one
// is left out (a tool result is cut by Claude Code long before).
const maxLine = 16 << 20

// streamLine is what acron reads of a line of the stream. The messages of
// the assistant hold the calls of tools (tool_use), and those of the user
// what the tools told (tool_result), with how their permission was
// decided.
type streamLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Content json.RawMessage `json:"content"` // blocks, or a string
	} `json:"message"`
	ToolResultMeta []struct {
		ID                 string `json:"id"`
		PermissionDecision struct {
			Decision string `json:"decision"`
		} `json:"permission_decision"`
	} `json:"tool_result_meta"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`    // tool_use
	Name      string          `json:"name"`  // tool_use
	Input     json.RawMessage `json:"input"` // tool_use
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"` // tool_result: a string, or blocks of text
	Text      string          `json:"text"`    // text
}

// readStream reads the output of claude -p of a prompt run, from its
// beginning: the stream of the messages of its session, a JSON object a
// line. What is not JSON (claude telling of an error before the session
// began, say) goes to log as it is.
func readStream(result *os.File, log io.Writer) *stream {
	s := &stream{}
	if _, err := result.Seek(0, io.SeekStart); err != nil {
		fmt.Fprintf(log, "== read the output of claude: %v\n", err)
		return s
	}
	type failure struct {
		id string
		store.ToolError
	}
	var (
		calls    = map[string]store.ToolError{} // by the ID of the call
		failures []failure
		rejected = map[string]bool{} // the calls whose permission was denied
		skip     bool                // the line is the rest of one cut
		long     int                 // lines longer than maxLine
	)
	br := bufio.NewReaderSize(result, 64<<10)
	for {
		line, tooLong, err := readLine(br)
		switch {
		case tooLong:
			long++
		case skip:
			skip = false
		case isCut(line):
			// outcap left out the middle: the line before it and the line
			// after it are cut.
			s.cut, skip = true, true
		case len(bytes.TrimSpace(line)) == 0:
		case line[0] != '{':
			log.Write(line)
			log.Write([]byte("\n"))
		default:
			var l streamLine
			if json.Unmarshal(line, &l) != nil {
				break // a line cut, before a line that tells it was
			}
			switch l.Type {
			case "result":
				var c claudeResult
				if json.Unmarshal(line, &c) == nil {
					s.result = &c
				}
			case "assistant":
				for _, b := range contentBlocks(l.Message.Content) {
					if b.Type == "tool_use" {
						s.calls++
						calls[b.ID] = store.ToolError{Tool: b.Name, Call: toolCall(b.Name, b.Input)}
					}
				}
			case "user":
				for _, m := range l.ToolResultMeta {
					if m.PermissionDecision.Decision == "reject" {
						rejected[m.ID] = true
					}
				}
				at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
				for _, b := range contentBlocks(l.Message.Content) {
					if b.Type != "tool_result" || !b.IsError {
						continue
					}
					e, ok := calls[b.ToolUseID]
					if !ok { // its call was left out
						e = store.ToolError{Tool: "unknown", Call: "unknown"}
					}
					e.At, e.Message = at, toolErrorText(b.Content)
					failures = append(failures, failure{b.ToolUseID, e})
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				fmt.Fprintf(log, "== read the output of claude: %v\n", err)
			}
			break
		}
	}
	if long > 0 {
		fmt.Fprintf(log, "== %d lines of the output of claude were longer than %d MiB, and were left out\n", long, maxLine>>20)
	}
	if s.cut {
		fmt.Fprintln(log, "== the output of claude was larger than the limit of the log: the tools it called between its beginning and its end are not counted")
	}
	// A call denied is told as an error too: it is kept as denied instead.
	if s.result != nil {
		for _, d := range s.result.PermissionDenials {
			var obj struct {
				ToolUseID string `json:"tool_use_id"`
			}
			if json.Unmarshal(d, &obj) == nil && obj.ToolUseID != "" {
				rejected[obj.ToolUseID] = true
			}
		}
	}
	for _, f := range failures {
		if f.id != "" && rejected[f.id] {
			continue
		}
		s.failed++
		if len(s.errors) < maxToolErrors {
			s.errors = append(s.errors, f.ToolError)
		}
	}
	return s
}

// readLine reads a line of r, without its line break; one longer than
// maxLine is read through and left out (tooLong). err is io.EOF at the end.
func readLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > maxLine+1 {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte("\n")), tooLong, err
	}
}

// isCut tells whether line is the one outcap puts where it left out the
// middle of an output.
func isCut(line []byte) bool {
	return bytes.HasPrefix(line, []byte("== ")) && bytes.Contains(line, []byte(" of output left out "))
}

// contentBlocks reads the content of a message: its blocks, or none for a
// message of text alone.
func contentBlocks(raw json.RawMessage) []contentBlock {
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

// toolErrorText is what a tool told of its error, on one line, without the
// tags Claude Code puts around it.
func toolErrorText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var parts []string
		for _, b := range contentBlocks(content) {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		text = strings.Join(parts, " ")
	}
	text = strings.NewReplacer("<tool_use_error>", "", "</tool_use_error>", "").Replace(text)
	return oneLine(text, maxToolError)
}

// tools gives run the calls of tools the stream tells of.
func (s *stream) tools(run *store.Run) {
	run.ToolCalls, run.FailedToolCalls, run.ToolErrors = s.calls, s.failed, s.errors
}

// decide fills in the status of a prompt run that ended by itself (waitErr
// from the process) and what its result tells, as classify does with
// onDenied, and writes its answer to log. Without a result, the exit code
// decides.
func (s *stream) decide(log io.Writer, run *store.Run, waitErr error, onDenied string) {
	c := s.result
	if c == nil {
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
	run.Status, run.ErrorKind, run.Error = classify(c, onDenied)
	if run.Status == store.StatusSuccess && waitErr != nil {
		// The result says it went well, but claude did not exit 0.
		run.Status, run.ErrorKind, run.Error = store.StatusFailed, "", waitErr.Error()
	}
}
