package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// FilePath is the settings file of acron, config.yaml in the data directory.
func (c *Config) FilePath() string { return filepath.Join(c.Home, "config.yaml") }

// file is what config.yaml holds.
type file struct {
	Name        string        `yaml:"name"`
	Timezone    string        `yaml:"timezone"`
	Lang        string        `yaml:"lang"`
	History     int           `yaml:"history"`
	HistoryDays *int          `yaml:"history_days"`
	Notify      notifyFile    `yaml:"notify"`
	Env         envFile       `yaml:"env"`
	Log         logFile       `yaml:"log"`
	Supervise   *bool         `yaml:"supervise"`
	Telemetry   telemetryFile `yaml:"telemetry"`
	Server      serverFile    `yaml:"server"`
}

type serverFile struct {
	URL string `yaml:"url"`
	ALB *struct {
		Region string `yaml:"region"`
		Signer string `yaml:"signer"`
	} `yaml:"alb"`
	Users struct {
		Write []string `yaml:"write"`
		Read  []string `yaml:"read"`
	} `yaml:"users"`
	MCP struct {
		Write        []string  `yaml:"write"`
		Clients      *[]string `yaml:"clients"`
		Registration bool      `yaml:"registration"`
	} `yaml:"mcp"`
	OIDC *struct {
		Issuer           string `yaml:"issuer"`
		ClientID         string `yaml:"client_id"`
		ClientSecretFile string `yaml:"client_secret_file"`
		HostedDomain     string `yaml:"hosted_domain"`
		AnyAccount       bool   `yaml:"any_account"`
	} `yaml:"oidc"`
}

// Server is how the daemon serves a team from a server (server mode): the
// URL the people and the clients reach it at, through a proxy that ends
// TLS. The zero Server is a daemon of one user on its own machine.
type Server struct {
	URL  *url.URL // nil for no server mode
	Host string   // the host (and port) of URL, as requests name it
	// ALB is the load balancer of AWS that logs the people in (OIDC) and
	// tells who they are, signed; nil for none.
	ALB *ALB
	// OIDC is the provider the people log in with to the dashboard (Google,
	// say), with acron as its client; nil for none.
	OIDC *OIDC
	// Writers and Readers are the people (e-mail addresses, or *@domain)
	// who may change and run, or only see.
	Writers, Readers []string
	// MCPWriters are the people who may change and run over MCP too (with
	// an OAuth token of acron); the others only see over MCP.
	MCPWriters []string
	// MCPClients are the clients of the MCP that acron takes by their
	// Client ID Metadata Document (CIMD): the https URLs of the documents,
	// which are their client_id (server.mcp.clients; ClaudeCodeClientID
	// when not given, none when given empty).
	MCPClients []string
	// MCPRegistration lets any client register itself (dynamic client
	// registration, RFC 7591: server.mcp.registration), for the clients
	// without a document of CIMD.
	MCPRegistration bool
}

// ClaudeCodeClientID is the client_id of Claude Code by CIMD: the URL of its
// document.
const ClaudeCodeClientID = "https://claude.ai/oauth/claude-code-client-metadata"

// checkClientIDURL checks a client_id of CIMD (draft-ietf-oauth-client-id-
// metadata-document 3): https, a path other than /, and no user, query,
// fragment or dot segment. It is compared as written, never normalized.
func checkClientIDURL(v string) error {
	u, err := url.Parse(v)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "":
		return errors.New("give an https URL")
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(v, "#"):
		return errors.New("no user, query or fragment")
	case u.Path == "" || u.Path == "/":
		return errors.New("give the path of the document")
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg == "." || seg == ".." {
			return errors.New("no . or .. in the path")
		}
	}
	return nil
}

// OIDC is a provider of OpenID Connect that acron sends the people to log
// in with, and the client acron is of it.
type OIDC struct {
	Issuer       string // such as https://accounts.google.com
	ClientID     string
	ClientSecret string // from client_secret_file or ACRON_OIDC_CLIENT_SECRET
	// HostedDomain is the domain of Google Workspace the people are of: the
	// hd claim of the ID token must be it. Empty with any_account: any
	// account of the provider, each person of server.users by address.
	HostedDomain string
}

// ALB is a load balancer of AWS whose OIDC authentication tells the daemon
// who the people are, in a JWT it signs (x-amzn-oidc-data).
type ALB struct {
	Region string // whose public keys check the signatures
	Signer string // the ARN of the load balancer, which the JWT names
}

// On reports whether the daemon is in server mode.
func (s Server) On() bool { return s.URL != nil }

// Secure reports whether the people reach the daemon over HTTPS, so that
// its cookies are sent over HTTPS only.
func (s Server) Secure() bool { return s.URL != nil && s.URL.Scheme == "https" }

// Origin is the origin of the dashboard as the browsers tell it.
func (s Server) Origin() string {
	if s.URL == nil {
		return ""
	}
	return s.URL.Scheme + "://" + s.URL.Host
}

// Server reads the server mode from config.yaml (server.url, such as
// https://acron.example.internal): only then may the daemon listen on an
// address other than the loopback, as its API and dashboard are reached
// through a proxy that ends TLS and authenticates.
func (c *Config) Server() (Server, error) {
	f, err := c.read()
	if err != nil {
		return Server{}, err
	}
	v := strings.TrimSpace(f.Server.URL)
	if v == "" {
		return Server{}, nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return Server{}, fmt.Errorf("%s: server.url %q: give the URL people reach acron at, such as https://acron.example.internal (no path)", c.FilePath(), v)
	}
	u.Path = ""
	out := Server{URL: u, Host: strings.ToLower(u.Host)}
	if a := f.Server.ALB; a != nil {
		region, signer := strings.TrimSpace(a.Region), strings.TrimSpace(a.Signer)
		if !regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`).MatchString(region) {
			return Server{}, fmt.Errorf("%s: server.alb.region %q: give the region of the load balancer, such as ap-northeast-1", c.FilePath(), region)
		}
		if !strings.HasPrefix(signer, "arn:aws:elasticloadbalancing:") {
			return Server{}, fmt.Errorf("%s: server.alb.signer %q: give the ARN of the load balancer (arn:aws:elasticloadbalancing:...)", c.FilePath(), signer)
		}
		out.ALB = &ALB{Region: region, Signer: signer}
	}
	for _, l := range []struct {
		key  string
		in   []string
		dest *[]string
	}{{"users.write", f.Server.Users.Write, &out.Writers}, {"users.read", f.Server.Users.Read, &out.Readers}, {"mcp.write", f.Server.MCP.Write, &out.MCPWriters}} {
		for _, v := range l.in {
			v, ascii := LowerEmail(v)
			local, domain, ok := strings.Cut(v, "@")
			if !ascii || !ok || local == "" || domain == "" || strings.ContainsAny(domain, "@*") || (strings.Contains(local, "*") && local != "*") {
				return Server{}, fmt.Errorf("%s: server.%s %q: give an e-mail address (of ASCII characters), or *@domain for all of the domain", c.FilePath(), l.key, v)
			}
			*l.dest = append(*l.dest, v)
		}
	}
	if o := f.Server.OIDC; o != nil {
		oidc, err := c.oidc(o.Issuer, o.ClientID, o.ClientSecretFile, o.HostedDomain, o.AnyAccount)
		if err != nil {
			return Server{}, err
		}
		out.OIDC = oidc
		// Any account of the provider: anyone may make one with an address
		// of a domain (one who left keeps theirs), so a domain lets no one in.
		if oidc.HostedDomain == "" {
			for key, list := range map[string][]string{"users.write": out.Writers, "users.read": out.Readers, "mcp.write": out.MCPWriters} {
				for _, v := range list {
					if strings.HasPrefix(v, "*@") {
						return Server{}, fmt.Errorf("%s: server.%s %q: with server.oidc.any_account, give each person by address, not *@domain (anyone may make an account of the provider with an address of the domain); or give hosted_domain to take the people of a domain of Google Workspace", c.FilePath(), key, v)
					}
				}
			}
		}
	}
	out.MCPClients, out.MCPRegistration = []string{ClaudeCodeClientID}, f.Server.MCP.Registration
	if f.Server.MCP.Clients != nil {
		out.MCPClients = nil
		for _, v := range *f.Server.MCP.Clients {
			v = strings.TrimSpace(v)
			if err := checkClientIDURL(v); err != nil {
				return Server{}, fmt.Errorf("%s: server.mcp.clients %q: %v (the URL of the document of the client, its client_id, such as %s)", c.FilePath(), v, err, ClaudeCodeClientID)
			}
			if strings.TrimRight(v, "/") == strings.TrimRight(out.Origin(), "/") || strings.HasPrefix(v, out.Origin()+"/") {
				return Server{}, fmt.Errorf("%s: server.mcp.clients %q: a client cannot be of acron itself", c.FilePath(), v)
			}
			out.MCPClients = append(out.MCPClients, v)
		}
	}
	if out.OIDC != nil && len(out.MCPClients) == 0 && !out.MCPRegistration {
		return Server{}, fmt.Errorf("%s: server.mcp: with clients empty and registration false, no client of the MCP can log in; give clients (such as %s) or registration: true", c.FilePath(), ClaudeCodeClientID)
	}
	if (len(out.Writers) > 0 || len(out.Readers) > 0) && out.ALB == nil && out.OIDC == nil {
		return Server{}, fmt.Errorf("%s: server.users needs server.alb or server.oidc, which tell who the people are", c.FilePath())
	}
	return out, nil
}

// oidc checks server.oidc and reads the secret of the client: from the file
// client_secret_file (which only the user may read, as the token), or else
// from ACRON_OIDC_CLIENT_SECRET.
func (c *Config) oidc(issuer, clientID, secretFile, domain string, anyAccount bool) (*OIDC, error) {
	issuer, clientID, domain = strings.TrimSpace(issuer), strings.TrimSpace(clientID), strings.ToLower(strings.TrimSpace(domain))
	if u, err := url.Parse(issuer); err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%s: server.oidc.issuer %q: give the https URL of the provider, such as https://accounts.google.com", c.FilePath(), issuer)
	}
	if clientID == "" {
		return nil, fmt.Errorf("%s: server.oidc.client_id: give the ID of the client of acron at the provider", c.FilePath())
	}
	// Who may log in is said, never left out: the people of a domain of
	// Google Workspace (hosted_domain), or any account (any_account: true).
	switch {
	case domain != "" && anyAccount:
		return nil, fmt.Errorf("%s: server.oidc: give hosted_domain or any_account, not both", c.FilePath())
	case domain == "" && !anyAccount:
		return nil, fmt.Errorf("%s: server.oidc: give hosted_domain (the people of a domain of Google Workspace, such as example.com), or any_account: true (any account of the provider, each person in server.users by address)", c.FilePath())
	case domain != "" && (strings.ContainsAny(domain, "@*/ ") || !strings.Contains(domain, ".")):
		return nil, fmt.Errorf("%s: server.oidc.hosted_domain %q: give the domain of Google Workspace the people are of, such as example.com", c.FilePath(), domain)
	}
	secret := os.Getenv("ACRON_OIDC_CLIENT_SECRET")
	if secretFile = strings.TrimSpace(secretFile); secretFile != "" {
		if !filepath.IsAbs(secretFile) {
			secretFile = filepath.Join(c.Home, secretFile)
		}
		b, err := readSecretFile(secretFile)
		if err != nil {
			return nil, fmt.Errorf("%s: server.oidc.client_secret_file: %w", c.FilePath(), err)
		}
		secret = string(b)
	}
	if secret = strings.TrimSpace(secret); secret == "" {
		return nil, fmt.Errorf("%s: server.oidc: give the secret of the client in client_secret_file, or in ACRON_OIDC_CLIENT_SECRET", c.FilePath())
	}
	return &OIDC{Issuer: strings.TrimRight(issuer, "/"), ClientID: clientID, ClientSecret: secret, HostedDomain: domain}, nil
}

// RoleOf is the role of the person of the e-mail address email: write when
// Writers has it, else read when Readers has it, else none ("").
func (s Server) RoleOf(email string) string {
	switch {
	case matchEmail(s.Writers, email):
		return "write"
	case matchEmail(s.Readers, email):
		return "read"
	}
	return ""
}

// MCPRoleOf is the most a person may do over MCP (server.mcp): write when
// MCPWriters has them, else read. The role over MCP is the least of it and
// RoleOf.
func (s Server) MCPRoleOf(email string) string {
	if matchEmail(s.MCPWriters, email) {
		return "write"
	}
	return "read"
}

// LowerEmail is the e-mail address v as the roles compare it: trimmed, and
// lowercase. ok is false for an address with characters not ASCII, which
// strings.ToLower would fold into ASCII (U+212A, the sign of Kelvin, into
// k), so that an address of another person could match a person or a
// domain of the lists.
func LowerEmail(v string) (string, bool) {
	v = strings.TrimSpace(v)
	b := []byte(v)
	for i, c := range b {
		switch {
		case c >= 0x80:
			return v, false
		case 'A' <= c && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b), true
}

// matchEmail reports whether list (e-mail addresses, *@domain) has email.
func matchEmail(list []string, email string) bool {
	email, ascii := LowerEmail(email)
	local, domain, ok := strings.Cut(email, "@")
	if !ascii || !ok || local == "" || domain == "" {
		return false
	}
	for _, v := range list {
		if v == email || v == "*@"+domain {
			return true
		}
	}
	return false
}

type telemetryFile struct {
	Endpoint string `yaml:"endpoint"`
}

// TelemetryEndpoint reads from config.yaml where the daemon sends its
// telemetry (telemetry.endpoint, the base URL of an OTLP/HTTP receiver such
// as http://localhost:4318); empty when the file does not say, and then the
// OTEL_EXPORTER_OTLP_* variables of the environment decide.
func (c *Config) TelemetryEndpoint() (string, error) {
	f, err := c.read()
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(f.Telemetry.Endpoint)
	if v != "" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return "", fmt.Errorf("%s: telemetry.endpoint %q: give the URL of an OTLP/HTTP receiver, such as http://localhost:4318", c.FilePath(), v)
	}
	return v, nil
}

type logFile struct {
	MaxSize string `yaml:"max_size"`
}

// Supervise reads from config.yaml whether the processes of runs run under a
// supervisor (acron supervise), apart from the daemon: supervise, true when
// the file does not say. false runs them from the daemon, as acron did
// before. Windows has no supervisors either way.
func (c *Config) Supervise() (bool, error) {
	f, err := c.read()
	if err != nil {
		return true, err
	}
	if f.Supervise == nil {
		return true, nil
	}
	return *f.Supervise, nil
}

// DefaultMaxOutput is the most bytes the log of a run holds, unless
// config.yaml says otherwise.
const DefaultMaxOutput = 10 << 20

// MaxOutput reads from config.yaml the most bytes the log of a run holds
// (log.max_size, such as 50MiB): past it, the log keeps the beginning and
// the end of the output. 0 is no limit; DefaultMaxOutput when the file does
// not say.
func (c *Config) MaxOutput() (int64, error) {
	f, err := c.read()
	if err != nil {
		return DefaultMaxOutput, err
	}
	v := strings.TrimSpace(f.Log.MaxSize)
	if v == "" {
		return DefaultMaxOutput, nil
	}
	n, err := parseSize(v)
	if err != nil {
		return DefaultMaxOutput, fmt.Errorf("%s: log.max_size %q: give a size such as 10MiB, 500KB or 0 for no limit", c.FilePath(), v)
	}
	if n != 0 && n < 64<<10 {
		return DefaultMaxOutput, fmt.Errorf("%s: log.max_size %q: give at least 64KiB, or 0 for no limit", c.FilePath(), v)
	}
	return n, nil
}

// parseSize reads a size in bytes: a number, with a unit of KiB, MiB, GiB
// (powers of 1024), KB, MB, GB (powers of 1000) or B, in any case.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	num, unit := s[:i], strings.ToLower(strings.TrimSpace(s[i:]))
	units := map[string]float64{"": 1, "b": 1, "kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "kb": 1e3, "mb": 1e6, "gb": 1e9}
	m, ok := units[unit]
	if num == "" || !ok {
		return 0, fmt.Errorf("bad size %q", s)
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f < 0 || f*m > 1<<50 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return int64(f * m), nil
}

type envFile struct {
	Pass       []string `yaml:"pass"`
	InheritAll bool     `yaml:"inherit_all"`
}

type notifyFile struct {
	OS      *bool  `yaml:"os"`
	Repeat  string `yaml:"repeat"`
	Missed  bool   `yaml:"missed"`
	Command string `yaml:"command"`
}

// Notify is how acron tells of the failures of jobs.
type Notify struct {
	OS      bool          // show notifications of the OS
	Repeat  time.Duration // tell of failures that go on again after this; 0 for never
	Missed  bool          // tell of missed times (the machine asleep, the daemon stopped) by notifications and the command too
	Command string        // a shell command to run on each event; empty for none
}

// DefaultRepeat is how often failures that go on are told of again, unless
// config.yaml says otherwise.
const DefaultRepeat = 24 * time.Hour

// Notify reads from config.yaml how acron tells of failures: notifications of
// the OS on, and reminders every 24h, unless the file says otherwise.
func (c *Config) Notify() (Notify, error) {
	n := Notify{OS: true, Repeat: DefaultRepeat}
	f, err := c.read()
	if err != nil {
		return n, err
	}
	if f.Notify.OS != nil {
		n.OS = *f.Notify.OS
	}
	if v := strings.TrimSpace(f.Notify.Repeat); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return n, fmt.Errorf("%s: notify.repeat %q: give a duration such as 24h, or 0 for no reminders", c.FilePath(), v)
		}
		n.Repeat = d
	}
	n.Command = strings.TrimSpace(f.Notify.Command)
	n.Missed = f.Notify.Missed
	return n, nil
}

// Lang tells the language of the texts the daemon writes, such as the
// schedules in words and the reasons of the queue: ja or en. ACRON_LANG sets
// it, then lang in config.yaml; otherwise it follows the locale (LC_ALL,
// LC_MESSAGES, LANG), and is en for any but Japanese. A service of the OS
// often has no locale, which lang in config.yaml stands in for.
func (c *Config) Lang() (string, error) {
	if l := envLang(); l != "" {
		return l, nil
	}
	f, err := c.read()
	if err != nil {
		return localeLang(), err
	}
	switch l := strings.ToLower(strings.TrimSpace(f.Lang)); l {
	case "ja", "en":
		return l, nil
	case "":
		return localeLang(), nil
	default:
		return localeLang(), fmt.Errorf("%s: lang %q: give ja or en", c.FilePath(), f.Lang)
	}
}

// MaxName is the longest name of a daemon, in characters.
const MaxName = 64

// Name reads the name of the daemon from config.yaml (name), which the
// dashboard shows and the telemetry gives as its instance, so that two
// daemons on one machine are told apart; empty for none.
func (c *Config) Name() (string, error) {
	f, err := c.read()
	if err != nil {
		return "", err
	}
	n := strings.TrimSpace(f.Name)
	if utf8.RuneCountInString(n) > MaxName || strings.IndexFunc(n, unicode.IsControl) >= 0 || !utf8.ValidString(n) {
		return "", fmt.Errorf("%s: name %q: give a name of up to %d characters, without control characters", c.FilePath(), f.Name, MaxName)
	}
	return n, nil
}

// read reads config.yaml; an empty file when there is none.
func (c *Config) read() (file, error) {
	var f file
	b, err := os.ReadFile(c.FilePath())
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("%s: %w", c.FilePath(), err)
	}
	return f, nil
}

// History reads from config.yaml how many runs each job keeps, unless the
// job says otherwise; 0 when the file does not say.
func (c *Config) History() (int, error) {
	b, err := os.ReadFile(c.FilePath())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var f file
	if err := yaml.Unmarshal(b, &f); err != nil {
		return 0, fmt.Errorf("%s: %w", c.FilePath(), err)
	}
	if f.History < 0 || f.History > 10000 {
		return 0, fmt.Errorf("%s: history %d: give the number of runs each job keeps, from 1 to 10000", c.FilePath(), f.History)
	}
	return f.History, nil
}

// MaxHistoryDays is the most days the runs of a job may be kept for.
const MaxHistoryDays = 366

// HistoryDays reads from config.yaml for how many days each job keeps its
// runs older than its history, without their output, unless the job says
// otherwise: 0 keeps none of them. set is false when the file does not say.
func (c *Config) HistoryDays() (days int, set bool, err error) {
	b, err := os.ReadFile(c.FilePath())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var f file
	if err := yaml.Unmarshal(b, &f); err != nil {
		return 0, false, fmt.Errorf("%s: %w", c.FilePath(), err)
	}
	if f.HistoryDays == nil {
		return 0, false, nil
	}
	if d := *f.HistoryDays; d < 0 || d > MaxHistoryDays {
		return 0, false, fmt.Errorf("%s: history_days %d: give the days each job keeps its older runs for, from 0 (none) to %d", c.FilePath(), d, MaxHistoryDays)
	}
	return *f.HistoryDays, true, nil
}

// Timezone reads the time zone of acron from config.yaml: the IANA name and
// its location. The name is empty when the file does not give one.
func (c *Config) Timezone() (string, *time.Location, error) {
	b, err := os.ReadFile(c.FilePath())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var f file
	if err := yaml.Unmarshal(b, &f); err != nil {
		return "", nil, fmt.Errorf("%s: %w", c.FilePath(), err)
	}
	name := strings.TrimSpace(f.Timezone)
	if name == "" {
		return "", nil, nil
	}
	loc, err := loadLocation(name)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", c.FilePath(), err)
	}
	return name, loc, nil
}

// EnsureTimezone reads the time zone of acron, and when config.yaml does
// not give one, writes there the time zone of the system, so that the times
// of acron stay the same when the system's changes (on a trip, say). The
// name is empty when there is none in the file and the system's is not
// known; acron then uses the local time of the system.
func (c *Config) EnsureTimezone() (string, *time.Location, error) {
	name, loc, err := c.Timezone()
	if err != nil || name != "" {
		return name, loc, err
	}
	name = SystemTimezone()
	if name == "" {
		return "", nil, nil
	}
	if loc, err = loadLocation(name); err != nil {
		return "", nil, nil
	}
	if err := c.writeTimezone(name); err != nil {
		return "", nil, err
	}
	return name, loc, nil
}

// writeTimezone sets timezone in config.yaml, keeping the rest of the file
// and its comments.
func (c *Config) writeTimezone(name string) error {
	var doc yaml.Node
	b, err := os.ReadFile(c.FilePath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", c.FilePath(), err)
		}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	m := doc.Content[0]
	set := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "timezone" {
			m.Content[i+1].SetString(name)
			set = true
		}
	}
	if !set {
		key := &yaml.Node{Kind: yaml.ScalarNode, Value: "timezone",
			HeadComment: "The time zone of the schedules and the times acron shows, unless a job or a group gives its own."}
		val := &yaml.Node{}
		val.SetString(name)
		m.Content = append(m.Content, key, val)
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return os.WriteFile(c.FilePath(), out.Bytes(), 0o600)
}

func loadLocation(name string) (*time.Location, error) {
	if name == "Local" {
		return nil, errors.New(`timezone "Local": give an IANA time zone such as Asia/Tokyo`)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("timezone %q: give an IANA time zone such as Asia/Tokyo", name)
	}
	return loc, nil
}

// localtime is the link that names the time zone of the system.
var localtime = "/etc/localtime"

// SystemTimezone tells the IANA name of the time zone of the system, from TZ
// or from the link /etc/localtime; empty when neither tells it.
func SystemTimezone() string {
	if v, ok := os.LookupEnv("TZ"); ok {
		v = strings.TrimPrefix(v, ":")
		if v == "" {
			return "UTC" // an empty TZ is UTC
		}
		if _, err := loadLocation(v); err == nil && !filepath.IsAbs(v) {
			return v
		}
		return ""
	}
	target, err := os.Readlink(localtime)
	if err != nil {
		return ""
	}
	_, name, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/")
	if !ok {
		return ""
	}
	if _, err := loadLocation(name); err != nil {
		return ""
	}
	return name
}

// readSecretFile reads a file of a secret, which only the user may read: on
// the systems of Unix, one that the group or the others may read or write is
// refused (Windows has no such bits; the data directory keeps its own ACL).
func readSecretFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: others may read it (%04o): make it the user's only, with chmod 600 %s", path, fi.Mode().Perm(), path)
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}
