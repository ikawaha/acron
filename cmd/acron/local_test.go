package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// testConfig is a data directory short enough for a socket path, and a free
// TCP address.
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	home, err := os.MkdirTemp("", "acr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return &config.Config{Home: home, Addr: addr}
}

func startDaemon(t *testing.T, cfg *config.Config) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan error, 1)
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, cfg, ready) }()
	if err := <-ready; err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// TestClientUsesSocket: the CLI talks to the daemon over the socket, and
// sends nothing to whatever listens on the TCP address while the daemon is
// down (the token squatting of the audit run-1).
func TestClientUsesSocket(t *testing.T) {
	if !localsock.Supported {
		t.Skip("no socket on this system")
	}
	cfg := testConfig(t)
	if _, err := cfg.EnsureToken(); err != nil {
		t.Fatal(err)
	}

	// A process of another user holds the port before the daemon starts.
	var mu sync.Mutex
	var got []string
	squat, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		t.Fatal(err)
	}
	fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
	})}
	go fake.Serve(squat)
	c, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(context.Background()); err == nil {
		t.Error("Status with no daemon succeeded")
	}
	if _, err := loginURL(cfg); err == nil {
		t.Error("loginURL with no daemon succeeded")
	}
	fake.Close()
	mu.Lock()
	if len(got) > 0 {
		t.Errorf("the listener on the port got %q", got)
	}
	mu.Unlock()

	// With the daemon, the CLI works with no token sent.
	startDaemon(t, cfg)
	c, err = newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Home != cfg.Home {
		t.Errorf("home = %q", st.Home)
	}

	// acron ui: a code for one use, given over the socket.
	u, err := loginURL(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := cfg.Token()
	if !strings.Contains(u, "/login?code=") || strings.Contains(u, tok) {
		t.Fatalf("url = %s", u)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var session *http.Cookie
	for i, want := range []int{http.StatusSeeOther, http.StatusUnauthorized} {
		res, err := noRedirect.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("login %d: status = %d, want %d", i+1, res.StatusCode, want)
		}
		for _, c := range res.Cookies() {
			if strings.HasPrefix(c.Name, "acron_session") {
				session = c
			}
		}
	}
	status := func() int {
		req, _ := http.NewRequest("GET", cfg.BaseURL()+"/api/status", nil)
		req.AddCookie(session)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if session == nil || session.Value == tok || status() != http.StatusOK {
		t.Fatalf("session %+v", session)
	}
	// acron ui -logout ends it, over the socket.
	if err := cmdUI(cfg, []string{"-logout"}); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != http.StatusUnauthorized {
		t.Errorf("after acron ui -logout: %d", got)
	}
}

// TestMCPRelay: `acron mcp serve` passes the stdio messages of Claude Code
// to the daemon over the socket.
func TestMCPRelay(t *testing.T) {
	cfg := testConfig(t)
	startDaemon(t, cfg)
	doer, host, err := daemonHTTP(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"no/such","params":{}}`,
		// The current protocol carries its version in each request, and
		// asks for the tool name in a header.
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_jobs","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	r := &mcpRelay{doer: doer, url: "http://" + host + "/mcp", out: &out}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.run(ctx, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	res := map[string]map[string]any{}
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		id, _ := json.Marshal(m["id"])
		res[string(id)] = m
	}
	if len(res) != 5 {
		t.Fatalf("responses = %s", out.String())
	}
	if v, _ := res["1"]["result"].(map[string]any)["protocolVersion"].(string); v == "" {
		t.Errorf("initialize: %v", res["1"])
	}
	tools, _ := res["2"]["result"].(map[string]any)["tools"].([]any)
	if len(tools) == 0 {
		t.Errorf("tools/list: %v", res["2"])
	}
	if res["3"]["result"] == nil {
		t.Errorf("tools/call: %v", res["3"])
	}
	if res["4"]["error"] == nil {
		t.Errorf("unknown method: %v", res["4"])
	}
	if res["5"]["result"] == nil {
		t.Errorf("tools/call of the current protocol: %v", res["5"])
	}
}

// TestMCPRelayNoDaemon: a request that cannot be passed on is answered with
// an error, so that Claude Code does not wait for it.
func TestMCPRelayNoDaemon(t *testing.T) {
	cfg := testConfig(t)
	doer, host, err := daemonHTTP(cfg, 0)
	if err != nil {
		if !localsock.Supported {
			t.Skip("no token on this system without a daemon")
		}
		t.Fatal(err)
	}
	var out bytes.Buffer
	r := &mcpRelay{doer: doer, url: "http://" + host + "/mcp", out: &out}
	in := `{"jsonrpc":"2.0","id":"a","method":"tools/list","params":{}}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	if err := r.run(context.Background(), strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID    string `json:"id"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || m.ID != "a" || !strings.Contains(m.Error.Message, "cannot reach") {
		t.Errorf("out = %s", out.String())
	}
}

func TestShellJoin(t *testing.T) {
	got := shellJoin([]string{"mcp", "add", "--env", "ACRON_HOME=/a b", "--", "/x/acron", "it's"})
	want := `mcp add --env 'ACRON_HOME=/a b' -- /x/acron 'it'\''s'`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestEncodeHeaderValue(t *testing.T) {
	for in, want := range map[string]string{
		"list_jobs":  "list_jobs",
		" x":         "=?base64?IHg=?=",
		"ジョブ":        "=?base64?44K444On44OW?=",
		"=?base64?a": "=?base64?PT9iYXNlNjQ/YQ==?=",
	} {
		if got := encodeHeaderValue(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func warningKinds(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	c, err := newClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, w := range st.Warnings {
		kinds = append(kinds, w.Kind)
	}
	return kinds
}

// TestPortTaken: when another process holds the TCP port, the daemon runs
// on the socket, tells that the dashboard is not available, and takes the
// port when it is free.
func TestPortTaken(t *testing.T) {
	if !localsock.Supported {
		t.Skip("no socket on this system")
	}
	old := tcpRetryInterval
	tcpRetryInterval = 50 * time.Millisecond
	t.Cleanup(func() { tcpRetryInterval = old })
	cfg := testConfig(t)
	squat, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		t.Fatal(err)
	}
	startDaemon(t, cfg)
	if got := warningKinds(t, cfg); !slices.Equal(got, []string{"dashboard_unavailable"}) {
		t.Errorf("warnings = %v", got)
	}

	squat.Close()
	deadline := time.Now().Add(10 * time.Second)
	for len(warningKinds(t, cfg)) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("the daemon did not take the free port")
		}
		time.Sleep(20 * time.Millisecond)
	}
	res, err := http.Get("http://" + cfg.Addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("dashboard: status = %d", res.StatusCode)
	}
}

// TestMCPOverTCPWarning: an MCP client that sends the token to the TCP
// address (a registration of an older acron) is told of by status.
func TestMCPOverTCPWarning(t *testing.T) {
	if !localsock.Supported {
		t.Skip("MCP over TCP is the way on this system")
	}
	cfg := testConfig(t)
	startDaemon(t, cfg)
	if got := warningKinds(t, cfg); len(got) != 0 {
		t.Fatalf("warnings = %v", got)
	}
	tok, err := cfg.Token()
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", "http://"+cfg.Addr+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	// The TCP address does not take the token (it is for the socket), and
	// tells of the old registration that sent it.
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("initialize over TCP: status = %d", res.StatusCode)
	}
	if got := warningKinds(t, cfg); !slices.Equal(got, []string{"mcp_over_tcp"}) {
		t.Errorf("warnings = %v", got)
	}
}

// TestMCPRelayEveryTool calls every tool of tools/list through the relay,
// in the older and the current protocol, so that a header the MCP server
// comes to ask for (as Mcp-Name, or Mcp-Param-* for arguments) shows here
// when goa-ai or the design changes. The arguments are empty, so many calls
// fail validation; what must not fail is the transport.
func TestMCPRelayEveryTool(t *testing.T) {
	cfg := testConfig(t)
	startDaemon(t, cfg)
	doer, host, err := daemonHTTP(cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	call := func(lines ...string) map[string]map[string]any {
		t.Helper()
		var out bytes.Buffer
		r := &mcpRelay{doer: doer, url: "http://" + host + "/mcp", out: &out}
		if err := r.run(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n")); err != nil {
			t.Fatal(err)
		}
		res := map[string]map[string]any{}
		for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("line %q: %v", line, err)
			}
			id, _ := json.Marshal(m["id"])
			res[string(id)] = m
		}
		return res
	}
	const initialize = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	list := call(initialize, `{"jsonrpc":"2.0","id":"list","method":"tools/list","params":{}}`)
	tools, _ := list[`"list"`]["result"].(map[string]any)["tools"].([]any)
	if len(tools) < 10 {
		t.Fatalf("tools/list: %v", list[`"list"`])
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	var lines []string
	var names []string
	for i, tool := range tools {
		name, _ := tool.(map[string]any)["name"].(string)
		names = append(names, name)
		n, _ := json.Marshal(name)
		lines = append(lines,
			fmt.Sprintf(`{"jsonrpc":"2.0","id":"old%d","method":"tools/call","params":{"name":%s,"arguments":{}}}`, i, n),
			fmt.Sprintf(`{"jsonrpc":"2.0","id":"new%d","method":"tools/call","params":{"name":%s,"arguments":{},%s}}`, i, n, meta))
	}
	res := call(append([]string{initialize}, lines...)...)
	for i, name := range names {
		for _, id := range []string{fmt.Sprintf(`"old%d"`, i), fmt.Sprintf(`"new%d"`, i)} {
			m, ok := res[id]
			if !ok {
				t.Errorf("%s %s: no response", name, id)
				continue
			}
			e, _ := m["error"].(map[string]any)
			if e == nil {
				continue
			}
			code, _ := e["code"].(float64)
			msg, _ := e["message"].(string)
			// -32020 is the header mismatch of MCP; -32000 is the relay's
			// own error; -32600 an invalid request (a header the legacy
			// protocol asks for).
			if code == -32020 || code == -32000 || code == -32600 || strings.Contains(msg, "header") {
				t.Errorf("%s %s: %v", name, id, e)
			}
		}
	}
}

// The daemon listens only on the loopback interface.
func TestLoopbackAddr(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:7319": true, "localhost:7319": true, "[::1]:7319": true, "127.0.0.2:7319": true,
		"0.0.0.0:7319": false, ":7319": false, "192.168.1.10:7319": false, "[::]:7319": false, "example.com:7319": false, "7319": false,
	} {
		if err := loopbackAddr(addr); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
	cfg := testConfig(t)
	cfg.Addr = "0.0.0.0:7319"
	if err := runDaemon(context.Background(), cfg, nil); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Errorf("runDaemon on 0.0.0.0: %v", err)
	}
}
