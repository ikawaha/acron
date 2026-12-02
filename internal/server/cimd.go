package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ikawaha/acron/internal/store"
)

// The clients of the MCP by their Client ID Metadata Document (CIMD,
// draft-ietf-oauth-client-id-metadata-document): the client_id is the https
// URL of a JSON document of the client, which acron fetches when the client
// comes, instead of a registration it keeps. acron takes only the clients
// the operator listed (server.mcp.clients), so that it fetches no URL a
// stranger names.

// The bounds of the fetch of a document.
const (
	cimdTimeout = 5 * time.Second
	cimdMaxSize = 5 << 10 // as the draft recommends
	// A document is kept as its Cache-Control says, within these.
	cimdMinAge     = 5 * time.Minute
	cimdMaxAge     = 24 * time.Hour
	cimdDefaultAge = time.Hour
)

// Why a client of CIMD is not taken.
var (
	errCIMDNotListed = errors.New("the client is not one acron takes (server.mcp.clients)")
	// errCIMDUnavailable is a fetch that may go next time (the network, a
	// timeout, a status of 5xx): an error to show, not one to keep.
	errCIMDUnavailable = errors.New("cannot fetch the document of the client")
)

// cimdResolver fetches, checks and keeps the documents of the clients.
type cimdResolver struct {
	listed map[string]bool
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cimdEntry
	fetch sync.Mutex // one fetch at a time: the clients are few
}

type cimdEntry struct {
	client store.OAuthClient
	until  time.Time
}

func newCIMDResolver(listed []string) *cimdResolver {
	m := map[string]bool{}
	for _, v := range listed {
		m[v] = true
	}
	return &cimdResolver{listed: m, client: cimdHTTPClient(false), now: time.Now, cache: map[string]cimdEntry{}}
}

// isCIMD reports whether id is a client_id of CIMD: acron's own are not
// URLs (acron_client_...).
func isCIMD(id string) bool { return strings.HasPrefix(id, "https://") }

// cimdHTTPClient fetches documents: no redirects, no cookies, a time limit,
// and no connection to an address of special use (RFC 6890: the loopback,
// private networks, link-local and the like), checked on the address dialed,
// so that a name resolving there cannot reach the network of the daemon.
// special lets those through, for the tests only.
func cimdHTTPClient(special bool) *http.Client {
	d := &net.Dialer{Timeout: cimdTimeout, Control: func(network, address string, _ syscall.RawConn) error {
		if special {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil || specialUse(ap.Addr()) {
			return fmt.Errorf("the document of a client is not fetched from %s", address)
		}
		return nil
	}}
	tr := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: cimdTimeout, ResponseHeaderTimeout: cimdTimeout,
		Proxy: nil, MaxIdleConns: 4, IdleConnTimeout: time.Minute}
	return &http.Client{Transport: tr, Timeout: cimdTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// specialUse reports whether a is an address of special use, which the
// document of a client is never fetched from.
func specialUse(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return true // loopback, link-local, multicast, unspecified, private
	}
	for _, p := range specialPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

var specialPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, v := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16",
	} {
		out = append(out, netip.MustParsePrefix(v))
	}
	return out
}()

// resolve returns the client of the client_id id from its document: kept,
// or fetched when not kept or past its time. A document fetched before is
// used on when fetching it again fails for a while (errCIMDUnavailable).
func (c *cimdResolver) resolve(ctx context.Context, id string) (store.OAuthClient, error) {
	if !c.listed[id] {
		return store.OAuthClient{}, errCIMDNotListed
	}
	now := c.now()
	c.mu.Lock()
	e, kept := c.cache[id]
	c.mu.Unlock()
	if kept && now.Before(e.until) {
		return e.client, nil
	}
	c.fetch.Lock()
	defer c.fetch.Unlock()
	c.mu.Lock()
	e, kept = c.cache[id]
	c.mu.Unlock()
	if kept && now.Before(e.until) { // fetched while this waited
		return e.client, nil
	}
	client, age, err := c.get(ctx, id)
	switch {
	case errors.Is(err, errCIMDUnavailable) && kept:
		return e.client, nil
	case err != nil:
		c.mu.Lock()
		delete(c.cache, id) // a document not good is not kept
		c.mu.Unlock()
		return store.OAuthClient{}, err
	}
	c.mu.Lock()
	c.cache[id] = cimdEntry{client: client, until: now.Add(age)}
	c.mu.Unlock()
	return client, nil
}

// get fetches and checks the document of id, and tells how long to keep it.
func (c *cimdResolver) get(ctx context.Context, id string) (store.OAuthClient, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, cimdTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return store.OAuthClient{}, 0, fmt.Errorf("the client_id is not a URL: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "acron")
	res, err := c.client.Do(req)
	if err != nil {
		return store.OAuthClient{}, 0, fmt.Errorf("%w: %v", errCIMDUnavailable, err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests:
		return store.OAuthClient{}, 0, fmt.Errorf("%w: status %d", errCIMDUnavailable, res.StatusCode)
	case res.StatusCode != http.StatusOK: // redirects too: not followed
		return store.OAuthClient{}, 0, fmt.Errorf("the document of the client: status %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, cimdMaxSize+1))
	if err != nil {
		return store.OAuthClient{}, 0, fmt.Errorf("%w: %v", errCIMDUnavailable, err)
	}
	if len(body) > cimdMaxSize {
		return store.OAuthClient{}, 0, fmt.Errorf("the document of the client is larger than %d bytes", cimdMaxSize)
	}
	client, err := checkCIMD(id, body)
	if err != nil {
		return store.OAuthClient{}, 0, err
	}
	return client, cacheAge(res.Header.Get("Cache-Control")), nil
}

// checkCIMD checks a document of a client (the draft 4 and 5, and the MCP):
// its client_id is the URL it came from; it names the client and its
// redirects; it holds no secret, as the client is public. acron takes the
// redirects on the loopback only, as for the clients that register.
func checkCIMD(id string, body []byte) (store.OAuthClient, error) {
	var d struct {
		ClientID     string          `json:"client_id"`
		ClientName   string          `json:"client_name"`
		RedirectURIs []string        `json:"redirect_uris"`
		Secret       json.RawMessage `json:"client_secret"`
		SecretExp    json.RawMessage `json:"client_secret_expires_at"`
		AuthMethod   *string         `json:"token_endpoint_auth_method"`
		AuthMethods  []string        `json:"token_endpoint_auth_methods_supported"`
		GrantTypes   []string        `json:"grant_types"`
		Response     []string        `json:"response_types"`
	}
	bad := func(why string) (store.OAuthClient, error) {
		return store.OAuthClient{}, errors.New("the document of the client: " + why)
	}
	if err := json.Unmarshal(body, &d); err != nil {
		return bad("not JSON")
	}
	switch {
	case d.ClientID != id:
		return bad("its client_id is not the URL it is at")
	case strings.TrimSpace(d.ClientName) == "":
		return bad("no client_name")
	case len(d.Secret) > 0 || len(d.SecretExp) > 0:
		return bad("a public client holds no client_secret")
	case d.AuthMethod != nil && *d.AuthMethod != "none":
		return bad("acron takes public clients only (token_endpoint_auth_method none)")
	case d.AuthMethods != nil && !contains(d.AuthMethods, "none"):
		return bad("acron takes public clients only (none in token_endpoint_auth_methods_supported)")
	case d.GrantTypes != nil && !contains(d.GrantTypes, "authorization_code"):
		return bad("no authorization_code in grant_types")
	case d.Response != nil && !contains(d.Response, "code"):
		return bad("no code in response_types")
	}
	var redirects []string
	for _, v := range d.RedirectURIs {
		if _, ok := loopbackRedirect(v); ok && len(v) <= 512 {
			redirects = append(redirects, v)
		}
	}
	if len(redirects) == 0 {
		return bad("no redirect_uris on the loopback (http://localhost, 127.0.0.1 or [::1]), which acron takes only")
	}
	return store.OAuthClient{ID: id, Name: cleanName(d.ClientName), RedirectURIs: redirects}, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// cacheAge is how long to keep a document by its Cache-Control (max-age),
// within cimdMinAge and cimdMaxAge; cimdDefaultAge when it says nothing.
func cacheAge(cc string) time.Duration {
	age := cimdDefaultAge
	for _, d := range strings.Split(cc, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(strings.ToLower(d)), "=")
		switch k {
		case "max-age":
			if n, err := strconv.Atoi(strings.Trim(v, `"`)); err == nil && n >= 0 {
				age = time.Duration(n) * time.Second
			}
		case "no-store", "no-cache":
			age = 0
		}
	}
	return min(max(age, cimdMinAge), cimdMaxAge)
}

// probe fetches the documents of the listed clients, for the daemon to tell
// at its start whether it can.
func (c *cimdResolver) probe(ctx context.Context) map[string]error {
	out := map[string]error{}
	for id := range c.listed {
		if _, err := c.resolve(ctx, id); err != nil {
			out[id] = err
		}
	}
	return out
}
