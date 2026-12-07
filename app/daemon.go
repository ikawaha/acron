package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// socketHost is the host of the requests on the socket, which the daemon
// does not check there.
const socketHost = "acron"

// daemon talks to the acron daemon over its socket, as the CLI does: the
// daemon takes the connections of its own user only, and asks for no token.
type daemon struct {
	cfg    *config.Config
	client *http.Client
}

func newDaemon(cfg *config.Config) *daemon {
	path := cfg.SocketPath()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return localsock.Dial(ctx, path)
	}}
	return &daemon{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second, Transport: tr}}
}

// proxy is the handler of the window: it passes every request of the page
// (the summary page of the dashboard and its API) to the daemon, and shows
// down instead when the daemon does not answer.
func (d *daemon) proxy(down http.Handler) http.Handler {
	target := &url.URL{Scheme: "http", Host: socketHost}
	p := httputil.NewSingleHostReverseProxy(target)
	p.Transport = d.client.Transport
	director := p.Director
	p.Director = func(r *http.Request) {
		director(r)
		r.Host = socketHost
		// The page's cookies and origin are the window's, of no use to the daemon.
		r.Header.Del("Cookie")
		r.Header.Del("Origin")
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "") {
			down.ServeHTTP(w, r)
			return
		}
		http.Error(w, "the acron daemon does not answer: "+err.Error(), http.StatusBadGateway)
	}
	return p
}

// get reads path of the API into v.
func (d *daemon) get(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+socketHost+path, nil)
	if err != nil {
		return err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	return json.NewDecoder(res.Body).Decode(v)
}

// status is what the menu bar shows: the jobs to see to.
type status struct {
	Failing int  // jobs whose last run did not succeed, but those whose failure was acknowledged
	Blocked int  // runs that cannot start until their job or group is changed
	Stalled bool // the scheduler is stuck
	Lang    string
}

// Attention is the number the menu bar shows.
func (s status) Attention() int { return s.Failing + s.Blocked }

func (d *daemon) status(ctx context.Context) (status, error) {
	var res struct {
		Failing  int               `json:"failing"`
		Acked    int               `json:"acknowledged"`
		Blocked  []json.RawMessage `json:"blocked"`
		Lang     string            `json:"lang"`
		Warnings []struct {
			Kind string `json:"kind"`
		} `json:"warnings"`
	}
	if err := d.get(ctx, "/api/status", &res); err != nil {
		return status{}, err
	}
	s := status{Failing: res.Failing - res.Acked, Blocked: len(res.Blocked), Lang: res.Lang}
	for _, w := range res.Warnings {
		s.Stalled = s.Stalled || w.Kind == "scheduler_stalled"
	}
	return s, nil
}

// event is an event of the daemon, as list_events returns it.
type event struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Job  string `json:"job"`
	Text string `json:"text"`
}

// events reads the events after the ID after, and the last ID there is. With
// after < 0, it reads none, only the last ID: the events before the app
// started are not told of again.
func (d *daemon) events(ctx context.Context, after int64) ([]event, int64, error) {
	q := "since=1m&limit=1"
	if after >= 0 {
		q = fmt.Sprintf("after=%d&limit=100", after)
	}
	var res struct {
		Events []event `json:"events"`
		LastID int64   `json:"last_id"`
	}
	if err := d.get(ctx, "/api/events?"+q, &res); err != nil {
		return nil, after, err
	}
	if after < 0 {
		return nil, res.LastID, nil
	}
	return res.Events, res.LastID, nil
}

// loginURL is the URL that opens the dashboard at hash in a browser, logged
// in with a code the daemon gives on the socket, as `acron ui` does.
func (d *daemon) loginURL(ctx context.Context, hash string) (string, error) {
	if !validHash(hash) {
		return "", fmt.Errorf("not a page of the dashboard: %q", hash)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+socketHost+"/local/login-code", nil)
	if err != nil {
		return "", err
	}
	res, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var body struct {
		Code string `json:"code"`
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get a login code: %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil || body.Code == "" {
		return "", fmt.Errorf("get a login code: %v", err)
	}
	return d.cfg.BaseURL() + "/login?code=" + url.QueryEscape(body.Code) + hash, nil
}

// validHash reports whether hash is a page of the dashboard that the page
// may ask the app to open: #jobs, #queue, #timeline, #compact, #jobs/<name>
// and #jobs/<name>/<run>, #state/<state>. The page may hold text from
// outside (the names of jobs are checked by the daemon), so nothing else
// goes into the URL the app opens.
func validHash(hash string) bool {
	rest, ok := strings.CutPrefix(hash, "#")
	if !ok || len(rest) > 300 {
		return false
	}
	for _, r := range rest {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/_-%.", r)) {
			return false
		}
	}
	page, _, _ := strings.Cut(rest, "/")
	switch page {
	case "jobs", "queue", "timeline", "compact", "state":
		return true
	}
	return false
}
