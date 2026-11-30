package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// cmdMCP prints, or runs with -add, the command that registers acron with
// Claude Code; `acron mcp serve` is the server it registers.
func cmdMCP(cfg *config.Config, args []string) error {
	if len(args) > 0 && args[0] == "serve" {
		doer, host, err := daemonHTTP(cfg, 0)
		if err != nil {
			return err
		}
		r := &mcpRelay{doer: doer, url: "http://" + host + "/mcp", out: os.Stdout}
		return r.run(context.Background(), os.Stdin)
	}
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	add := fs.Bool("add", false, "run the command instead of printing it; an acron registered before is replaced")
	scope := fs.String("scope", "user", "scope of the registration: user, project or local")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The relay finds the daemon as this command does.
	var env []string
	for _, k := range []string{"ACRON_HOME", "ACRON_ADDR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, "--env", k+"="+v)
		}
	}
	claudeArgs := append([]string{"mcp", "add", "--scope", *scope, "acron"}, env...)
	claudeArgs = append(claudeArgs, "--", exe, "mcp", "serve")
	if !*add {
		fmt.Println("claude " + shellJoin(claudeArgs))
		if hint := daemonHint(cfg); hint != "" {
			fmt.Fprintln(stderr, hint)
		}
		return nil
	}
	// A registration of an older version (HTTP with the token) is replaced.
	_ = exec.Command("claude", "mcp", "remove", "--scope", *scope, "acron").Run()
	cmd := exec.Command("claude", claudeArgs...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	if hint := daemonHint(cfg); hint != "" {
		fmt.Fprintln(stdout, hint)
	}
	return nil
}

// daemonHint is what to do for the relay to reach the daemon, or "" when
// it does: registering the relay starts no daemon, and Claude Code tells
// only that it cannot reach it.
func daemonHint(cfg *config.Config) string {
	if daemonReachable(cfg) {
		return ""
	}
	if installed, err := serviceInstalled(cfg); err == nil && !installed {
		return "note: the daemon of acron does not run, and is not registered with the service manager; start it with: acron install && acron start, then reconnect acron in Claude Code (/mcp)"
	}
	return "note: the daemon of acron does not run; start it with: acron start (when it does not start, see daemon.log in " + cfg.Home + "), then reconnect acron in Claude Code (/mcp)"
}

// daemonReachable tells whether the daemon answers on its socket, as the
// relay talks to it.
func daemonReachable(cfg *config.Config) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c, err := localsock.Dial(ctx, cfg.SocketPath())
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// shellJoin quotes the arguments for a POSIX shell where they need it.
func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@", r))
		}) < 0 {
			q[i] = a
			continue
		}
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// MCP protocol versions and metadata, as the daemon's MCP server (goa-ai)
// takes them over HTTP.
const (
	mcpLegacyVersion   = "2025-11-25"
	mcpVersionMetaKey  = "io.modelcontextprotocol/protocolVersion"
	mcpRelayErrorCode  = -32000
	mcpMaxMessageBytes = 64 << 20
)

// mcpRelay passes the MCP messages that Claude Code writes on the standard
// input to the daemon's /mcp endpoint, one HTTP request each, and writes
// the responses on the standard output, one line each (the stdio transport
// of MCP).
type mcpRelay struct {
	doer interface {
		Do(*http.Request) (*http.Response, error)
	}
	url string
	out io.Writer

	outMu   sync.Mutex
	mu      sync.Mutex
	version string // negotiated by initialize, for the calls after it
}

func (r *mcpRelay) run(ctx context.Context, in io.Reader) error {
	br := bufio.NewReaderSize(in, 64<<10)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > mcpMaxMessageBytes {
			return fmt.Errorf("an MCP message is larger than %d bytes", mcpMaxMessageBytes)
		}
		if msg := bytes.TrimSpace(line); len(msg) > 0 {
			// initialize is answered before the others are sent, so that
			// they carry the version it negotiated.
			if isInitialize(msg) {
				r.forward(ctx, msg)
			} else {
				wg.Add(1)
				go func() { defer wg.Done(); r.forward(ctx, msg) }()
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type mcpEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Meta   map[string]json.RawMessage `json:"_meta"`
		Name   *string                    `json:"name"`
		URI    *string                    `json:"uri"`
		TaskID *string                    `json:"taskId"`
	} `json:"params"`
}

// nameHeader is the Mcp-Name header of a message, which the HTTP transport
// of MCP asks for: the tool or prompt name, the resource URI or the task ID.
func (e mcpEnvelope) nameHeader() (string, bool) {
	var v *string
	switch e.Method {
	case "tools/call", "prompts/get":
		v = e.Params.Name
	case "resources/read":
		v = e.Params.URI
	case "tasks/get", "tasks/update", "tasks/cancel":
		v = e.Params.TaskID
	}
	if v == nil {
		return "", false
	}
	return encodeHeaderValue(*v), true
}

// encodeHeaderValue writes a value that is not plain printable ASCII as
// =?base64?...?=, as MCP does for its headers.
func encodeHeaderValue(v string) string {
	unsafe := strings.HasPrefix(v, "=?base64?") || strings.TrimSpace(v) != v
	for i := range len(v) {
		if v[i] < 0x20 || v[i] > 0x7e {
			unsafe = true
		}
	}
	if !unsafe {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

func isInitialize(msg []byte) bool {
	var e mcpEnvelope
	return json.Unmarshal(msg, &e) == nil && e.Method == "initialize"
}

// forward sends one message to the daemon and writes its response.
func (r *mcpRelay) forward(ctx context.Context, msg []byte) {
	var e mcpEnvelope
	if err := json.Unmarshal(msg, &e); err != nil {
		// Not one JSON-RPC message (a batch, or broken): the daemon tells.
		e = mcpEnvelope{}
	}
	if e.Method == "" {
		if len(e.ID) > 0 {
			return // a response of Claude Code; the daemon sends no requests
		}
	}
	hasID := len(e.ID) > 0 && string(e.ID) != "null"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(msg))
	if err != nil {
		r.fail(e.ID, hasID, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if e.Method != "" {
		req.Header.Set("Mcp-Method", e.Method)
	}
	if name, ok := e.nameHeader(); ok {
		req.Header.Set("Mcp-Name", name)
	}
	if v := r.versionOf(e); v != "" {
		req.Header.Set("MCP-Protocol-Version", v)
	}
	res, err := r.doer.Do(req)
	if err != nil {
		r.fail(e.ID, hasID, fmt.Errorf("cannot reach the acron daemon (start it with `acron start`): %w", err))
		return
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, mcpMaxMessageBytes))
	if err != nil {
		r.fail(e.ID, hasID, err)
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		if hasID && res.StatusCode != http.StatusAccepted {
			r.fail(e.ID, hasID, fmt.Errorf("the acron daemon answered %s", res.Status))
		}
		return
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		r.fail(e.ID, hasID, fmt.Errorf("the acron daemon answered %s: %s", res.Status, firstLine(body)))
		return
	}
	if e.Method == "initialize" {
		r.remember(compact.Bytes())
	}
	r.write(compact.Bytes())
}

// versionOf is the MCP-Protocol-Version header of a message: the version in
// its metadata, or the one initialize negotiated. initialize has none.
func (r *mcpRelay) versionOf(e mcpEnvelope) string {
	if raw, ok := e.Params.Meta[mcpVersionMetaKey]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	if e.Method == "initialize" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.version != "" {
		return r.version
	}
	return mcpLegacyVersion
}

func (r *mcpRelay) remember(res []byte) {
	var v struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(res, &v) == nil && v.Result.ProtocolVersion != "" {
		r.mu.Lock()
		r.version = v.Result.ProtocolVersion
		r.mu.Unlock()
	}
}

// fail answers a request that could not be passed on with a JSON-RPC error,
// so that Claude Code does not wait for it.
func (r *mcpRelay) fail(id json.RawMessage, hasID bool, err error) {
	fmt.Fprintln(os.Stderr, "acron mcp:", err)
	if !hasID {
		return
	}
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": mcpRelayErrorCode, "message": err.Error()},
	})
	r.write(b)
}

func (r *mcpRelay) write(b []byte) {
	r.outMu.Lock()
	defer r.outMu.Unlock()
	r.out.Write(append(b, '\n'))
}

func firstLine(b []byte) string {
	s, _, _ := strings.Cut(string(b), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
