package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ikawaha/acron/internal/schedule"
	"github.com/ikawaha/acron/internal/store"
)

// Ext is the extension of a job file. The name of the file without it is the
// name of the job.
const Ext = ".yaml"

// namePattern is what a job name, and so a file name, may be.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidName reports whether a job name may be used, also as a file name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// jobFile is the content of a job file. The order of the fields is the order
// in which a new file lists them.
type jobFile struct {
	ID             int64         `yaml:"id,omitempty"`
	Description    string        `yaml:"description,omitempty"`
	Tags           []string      `yaml:"tags,omitempty,flow"`
	Kind           string        `yaml:"kind"`
	Schedule       *fileSchedule `yaml:"schedule"`
	Groups         []string      `yaml:"groups,omitempty,flow"`
	Weight         int           `yaml:"weight,omitempty"`
	MaxWait        string        `yaml:"max_wait,omitempty"`
	Interruptible  bool          `yaml:"interruptible,omitempty"`
	StopGrace      string        `yaml:"stop_grace,omitempty"`
	Spread         string        `yaml:"spread,omitempty"`
	History        int           `yaml:"history,omitempty"`
	HistoryDays    int           `yaml:"history_days,omitempty"`
	CatchUp        string        `yaml:"catch_up,omitempty"`
	Timeout        string        `yaml:"timeout,omitempty"`
	Workdir        string        `yaml:"workdir"`
	Model          string        `yaml:"model,omitempty"`
	PermissionMode string        `yaml:"permission_mode,omitempty"`
	AllowedTools   []string      `yaml:"allowed_tools,omitempty"`
	// DisallowedTools are denied; Tools, when given, are the only built-in
	// tools ([] for none). Left out, Tools keeps the default set.
	DisallowedTools []string     `yaml:"disallowed_tools,omitempty"`
	Tools           *[]string    `yaml:"tools,omitempty,flow"`
	Sandbox         *fileSandbox `yaml:"sandbox,omitempty"`
	OnDenied        string       `yaml:"on_denied,omitempty"` // warn (the default) or fail: whether a denied tool fails a run
	Notify          *bool        `yaml:"notify,omitempty"`    // false: do not tell of its failures
	NotifyCommand   string       `yaml:"notify_command,omitempty"`
	NotifyOn        []string     `yaml:"notify_on,flow,omitempty"` // started, finished: the runs to tell of besides the failures
	Retry           *fileRetry   `yaml:"retry,omitempty"`
	Blackout        []string     `yaml:"blackout,omitempty,flow"`
	Check           *fileCheck   `yaml:"check,omitempty"`
	Command         string       `yaml:"command,omitempty"`
	Prompt          string       `yaml:"prompt,omitempty"`
}

// Defaults of the fields a file may leave out.
const (
	defaultTimeout = 30 * time.Minute
	maxTimeout     = 24 * time.Hour
)

// decode reads a job file. The job is named after the file; its ID is 0 when
// the file has none. It does not validate the job beyond the format.
func decode(name string, b []byte) (*store.Job, error) {
	var f jobFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	timeout := defaultTimeout
	if f.Timeout != "" {
		d, err := time.ParseDuration(f.Timeout)
		if err != nil {
			return nil, fmt.Errorf("timeout %q: write it as a duration such as 30m or 2h", f.Timeout)
		}
		timeout = d
	}
	if timeout < time.Minute || timeout > maxTimeout || timeout%time.Minute != 0 {
		return nil, fmt.Errorf("timeout %q: give whole minutes from 1m to 24h", f.Timeout)
	}
	if f.Schedule == nil {
		return nil, errors.New("the job needs a schedule")
	}
	weight := 1
	if f.Weight != 0 {
		weight = f.Weight
	}
	if weight < 1 {
		return nil, fmt.Errorf("weight %d: give the number of slots the job takes in each of its groups, 1 or more", f.Weight)
	}
	maxWait, err := ParseDuration("max_wait", f.MaxWait)
	if err != nil {
		return nil, err
	}
	grace, err := ParseDuration("stop_grace", f.StopGrace)
	if err != nil {
		return nil, err
	}
	spread, err := ParseDuration("spread", f.Spread)
	if err != nil {
		return nil, err
	}
	retry, err := f.Retry.retry()
	if err != nil {
		return nil, err
	}
	check, err := f.Check.check()
	if err != nil {
		return nil, err
	}
	catchUp := f.CatchUp
	if catchUp == "" {
		catchUp = store.CatchUpOnce
	}
	return &store.Job{
		ID:              f.ID,
		Name:            name,
		Description:     f.Description,
		Schedule:        f.Schedule.spec,
		ScheduleSource:  f.Schedule.source,
		Kind:            f.Kind,
		Prompt:          f.Prompt,
		Command:         f.Command,
		Workdir:         f.Workdir,
		AllowedTools:    f.AllowedTools,
		DisallowedTools: f.DisallowedTools,
		Tools:           toolsOf(f.Tools),
		Quiet:           f.Notify != nil && !*f.Notify,
		NotifyCommand:   f.NotifyCommand,
		NotifyOn:        f.NotifyOn,
		Retry:           retry,
		Blackout:        f.Blackout,
		Check:           check,
		Sandbox:         f.Sandbox.sandbox(),
		OnDenied:        f.OnDenied,
		PermissionMode:  f.PermissionMode,
		Model:           f.Model,
		TimeoutSec:      int(timeout / time.Second),
		CatchUp:         catchUp,
		Groups:          f.Groups,
		Tags:            f.Tags,
		Weight:          weight,
		MaxWait:         maxWait,
		Interruptible:   f.Interruptible,
		StopGrace:       grace,
		Spread:          spread,
		History:         f.History,
		HistoryDays:     f.HistoryDays,
	}, nil
}

func toFile(j *store.Job) jobFile {
	return jobFile{
		ID:              j.ID,
		Description:     j.Description,
		Kind:            j.Kind,
		Schedule:        &fileSchedule{spec: j.Schedule, source: j.ScheduleSource},
		Workdir:         j.Workdir,
		Model:           j.Model,
		PermissionMode:  j.PermissionMode,
		AllowedTools:    j.AllowedTools,
		DisallowedTools: j.DisallowedTools,
		Tools:           toolsPtr(j.Tools),
		Notify:          notifyOf(j),
		NotifyCommand:   j.NotifyCommand,
		NotifyOn:        j.NotifyOn,
		Retry:           retryFile(j.Retry),
		Blackout:        j.Blackout,
		Check:           checkFile(j.Check),
		Sandbox:         sandboxFile(j.Sandbox),
		OnDenied:        j.OnDenied,
		Command:         j.Command,
		Prompt:          j.Prompt,
		CatchUp:         j.CatchUp,
		Groups:          j.Groups,
		Tags:            j.Tags,
		Weight:          weightOf(j),
		MaxWait:         maxWaitOf(j),
		Interruptible:   j.Interruptible,
		StopGrace:       stopGraceOf(j),
		Spread:          spreadOf(j),
		History:         j.History,
		HistoryDays:     j.HistoryDays,
		Timeout:         formatTimeout(time.Duration(j.TimeoutSec) * time.Second),
	}
}

// fileRetry is the retry of a job as a file writes it; the fields left out
// take the defaults.
type fileRetry struct {
	MaxAttempts int      `yaml:"max_attempts,omitempty"`
	Backoff     string   `yaml:"backoff,omitempty"`
	On          []string `yaml:"on,omitempty,flow"`
}

func (f *fileRetry) retry() (*store.Retry, error) {
	if f == nil {
		return nil, nil
	}
	r := &store.Retry{MaxAttempts: f.MaxAttempts, On: f.On}
	if f.Backoff != "" {
		d, err := time.ParseDuration(f.Backoff)
		if err != nil {
			return nil, fmt.Errorf("retry.backoff %q: write it as a duration such as 1m or 30s", f.Backoff)
		}
		r.Backoff = d
	}
	return r, nil
}

// retryFile writes a retry, leaving out the defaults.
func retryFile(r *store.Retry) *fileRetry {
	if r == nil {
		return nil
	}
	f := &fileRetry{}
	if r.MaxAttempts != store.DefaultRetryAttempts {
		f.MaxAttempts = r.MaxAttempts
	}
	if r.Backoff != store.DefaultRetryBackoff {
		f.Backoff = FormatDuration(r.Backoff)
	}
	if !slices.Equal(r.On, store.DefaultRetryOn) {
		f.On = r.On
	}
	return f
}

// fileCheck is the check of a job as a file writes it; the fields left out
// take the defaults.
type fileCheck struct {
	Command         string `yaml:"command"`
	Timeout         string `yaml:"timeout,omitempty"`
	Dedupe          *bool  `yaml:"dedupe,omitempty"`
	DedupeTTLDays   int    `yaml:"dedupe_ttl_days,omitempty"`
	MaxItems        int    `yaml:"max_items,omitempty"`
	MaxItemAttempts int    `yaml:"max_item_attempts,omitempty"`
	Mode            string `yaml:"mode,omitempty"`
}

func (f *fileCheck) check() (*store.Check, error) {
	if f == nil {
		return nil, nil
	}
	c := &store.Check{Command: f.Command, Dedupe: f.Dedupe == nil || *f.Dedupe, MaxItems: f.MaxItems, MaxItemAttempts: f.MaxItemAttempts, Mode: f.Mode,
		DedupeTTL: time.Duration(f.DedupeTTLDays) * 24 * time.Hour}
	if f.Timeout != "" {
		d, err := time.ParseDuration(f.Timeout)
		if err != nil {
			return nil, fmt.Errorf("check.timeout %q: write it as a duration such as 30s or 2m", f.Timeout)
		}
		c.Timeout = d
	}
	return c, nil
}

// checkFile writes a check, leaving out the defaults.
func checkFile(c *store.Check) *fileCheck {
	if c == nil {
		return nil
	}
	f := &fileCheck{Command: c.Command}
	if c.Mode == store.CheckPerItem {
		f.Mode = c.Mode
	}
	if c.Timeout != store.DefaultCheckTimeout {
		f.Timeout = FormatDuration(c.Timeout)
	}
	if !c.Dedupe {
		no := false
		f.Dedupe = &no
	}
	if c.DedupeTTL != store.DefaultDedupeTTL {
		f.DedupeTTLDays = int(c.DedupeTTL / (24 * time.Hour))
	}
	if c.MaxItems != store.DefaultMaxItems {
		f.MaxItems = c.MaxItems
	}
	if c.MaxItemAttempts != store.DefaultMaxItemAttempts {
		f.MaxItemAttempts = c.MaxItemAttempts
	}
	return f
}

// fileSandbox is the sandbox of a prompt job as a file writes it; sandbox: {}
// runs the job in the sandbox with the defaults.
type fileSandbox struct {
	Read      []string `yaml:"read,omitempty,flow"`
	Write     []string `yaml:"write,omitempty,flow"`
	Network   []string `yaml:"network,omitempty,flow"`
	AllowBash bool     `yaml:"allow_bash,omitempty"`
}

func (f *fileSandbox) sandbox() *store.Sandbox {
	if f == nil {
		return nil
	}
	return &store.Sandbox{Read: f.Read, Write: f.Write, Network: f.Network, AllowBash: f.AllowBash}
}

func sandboxFile(s *store.Sandbox) *fileSandbox {
	if s == nil {
		return nil
	}
	return &fileSandbox{Read: s.Read, Write: s.Write, Network: s.Network, AllowBash: s.AllowBash}
}

// weightOf is the weight of a job as a file writes it: left out when it is 1.
func weightOf(j *store.Job) int {
	if j.Weight > 1 {
		return j.Weight
	}
	return 0
}

func maxWaitOf(j *store.Job) string {
	if j.MaxWait <= 0 {
		return ""
	}
	return FormatDuration(j.MaxWait)
}

// spreadOf is the spread of a job as a file writes it: left out when none.
func spreadOf(j *store.Job) string {
	if j.Spread <= 0 {
		return ""
	}
	return FormatDuration(j.Spread)
}

// stopGraceOf is the stop_grace of a job as a file writes it: left out when
// it is the default.
func stopGraceOf(j *store.Job) string {
	if j.StopGrace <= 0 || j.StopGrace == store.DefaultStopGrace {
		return ""
	}
	return FormatDuration(j.StopGrace)
}

// formatTimeout writes a timeout of whole minutes as 30m, 2h or 1h30m.
func formatTimeout(d time.Duration) string {
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

// encode writes a job as a file. Given the content of the file it replaces,
// it changes only the fields that differ, so that comments and the order the
// user gave stay.
func encode(j *store.Job, old []byte) ([]byte, error) {
	return encodeValue(toFile(j), old, impliedJobFields)
}

// impliedJobFields are the fields of a job file that a new file writes, but
// that a file which leaves them out is not given while they keep their
// default: a change of another field does not add them.
var impliedJobFields = map[string]string{
	"timeout":  formatTimeout(defaultTimeout),
	"catch_up": store.CatchUpOnce,
}

// encodeValue writes v, a struct of a file, as encode does. A field of
// implied with that value is not added to old.
func encodeValue(v any, old []byte, implied map[string]string) ([]byte, error) {
	var fresh yaml.Node
	if err := fresh.Encode(v); err != nil {
		return nil, err
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{&fresh}}
	if len(old) > 0 {
		var prev yaml.Node
		if err := yaml.Unmarshal(old, &prev); err == nil && len(prev.Content) == 1 && prev.Content[0].Kind == yaml.MappingNode {
			merge(prev.Content[0], &fresh, implied)
			doc = &prev
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// merge makes the mapping dst hold the keys and values of src: it replaces
// the values that differ, appends the new keys (but those of implied with
// that value) and removes the keys src does not have. The keys it keeps keep
// their comments and their order.
func merge(dst, src *yaml.Node, implied map[string]string) {
	want := map[string]*yaml.Node{}
	var order []string
	for i := 0; i+1 < len(src.Content); i += 2 {
		k := src.Content[i].Value
		want[k] = src.Content[i+1]
		order = append(order, k)
	}
	seen := map[string]bool{}
	content := dst.Content[:0:0]
	for i := 0; i+1 < len(dst.Content); i += 2 {
		k, v := dst.Content[i], dst.Content[i+1]
		nv, ok := want[k.Value]
		if !ok {
			continue
		}
		seen[k.Value] = true
		if !sameValue(v, nv) && !(k.Value == "schedule" && sameSchedule(v, nv)) {
			nv.HeadComment, nv.LineComment, nv.FootComment = v.HeadComment, v.LineComment, v.FootComment
			if nv.Kind != yaml.ScalarNode && nv.Style&yaml.FlowStyle == 0 && nv.LineComment != "" {
				// A value on its own lines, such as a schedule that becomes a
				// mapping, would carry the comment to the line after it: the
				// comment stays on the line of the key.
				if k.LineComment == "" {
					k.LineComment = nv.LineComment
				}
				nv.LineComment = ""
			}
			if v.Kind == yaml.ScalarNode && nv.Kind == yaml.ScalarNode && nv.Tag == "!!str" {
				nv.Style = v.Style // the quotes the user chose
			}
			v = nv
		}
		content = append(content, k, v)
	}
	for i, k := range order {
		if seen[k] {
			continue
		}
		if v, ok := implied[k]; ok && src.Content[2*i+1].Kind == yaml.ScalarNode && src.Content[2*i+1].Value == v {
			continue
		}
		content = append(content, src.Content[2*i], src.Content[2*i+1])
	}
	dst.Content = content
}

// sameValue reports whether two nodes hold the same data, whatever their style.
func sameValue(a, b *yaml.Node) bool {
	var va, vb any
	if a.Decode(&va) != nil || b.Decode(&vb) != nil {
		return false
	}
	ba, err1 := yaml.Marshal(va)
	bb, err2 := yaml.Marshal(vb)
	return err1 == nil && err2 == nil && bytes.Equal(ba, bb)
}

// sameSchedule reports whether two schedule nodes that are both mappings
// mean the same schedule, written in other ways (09:00 or 9:00, the days in
// another order), so that the way the user wrote it stays. A string and a
// mapping are not the same: a schedule that the API changed is written as a
// mapping.
func sameSchedule(a, b *yaml.Node) bool {
	if a.Kind != yaml.MappingNode || b.Kind != yaml.MappingNode {
		return false
	}
	var sa, sb fileSchedule
	return a.Decode(&sa) == nil && b.Decode(&sb) == nil && sa.spec.Equal(sb.spec)
}

// setID writes the ID into the content of a file, keeping the rest of it.
func setID(b []byte, id int64) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the file is not a mapping")
	}
	m := doc.Content[0]
	v := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(id)}
	found := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "id" {
			m.Content[i+1] = v
			found = true
		}
	}
	if !found {
		k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "id"}
		if len(m.Content) > 0 {
			// The comment at the top of the file stays at the top.
			k.HeadComment, m.Content[0].HeadComment = m.Content[0].HeadComment, ""
		}
		m.Content = append([]*yaml.Node{k, v}, m.Content...)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// fileSchedule is the schedule of a job file: a string, such as a cron
// expression or a short form (see schedule.Parse), or a mapping of the type
// and its fields. A string is written back as it was.
type fileSchedule struct {
	spec   schedule.Spec
	source string // the string, when the file gives one
}

// scheduleMapping is the schedule written as a mapping.
type scheduleMapping struct {
	Type     string     `yaml:"type"`
	Interval string     `yaml:"interval,omitempty"`
	Days     stringList `yaml:"days,omitempty"`
	Day      int        `yaml:"day,omitempty"`
	At       stringList `yaml:"at,omitempty"`
	Expr     string     `yaml:"expr,omitempty"`
	Timezone string     `yaml:"timezone,omitempty"`

	Within      string `yaml:"within,omitempty"`
	MinInterval string `yaml:"min_interval,omitempty"`
	Anchor      string `yaml:"anchor,omitempty"`
	RetryAfter  string `yaml:"retry_after,omitempty"`
}

var scheduleKeys = map[string]bool{
	"type": true, "interval": true, "at": true, "days": true, "day": true, "expr": true, "timezone": true,
	"within": true, "min_interval": true, "anchor": true, "retry_after": true,
}

func (f *fileSchedule) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		s, err := schedule.Parse(n.Value)
		if err != nil {
			return fmt.Errorf("schedule %q: %w", n.Value, err)
		}
		f.spec, f.source = s, strings.TrimSpace(n.Value)
		return nil
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i].Value; !scheduleKeys[k] {
				return fmt.Errorf("schedule: line %d: unknown field %q", n.Content[i].Line, k)
			}
		}
		var m scheduleMapping
		if err := n.Decode(&m); err != nil {
			return fmt.Errorf("schedule: %w", err)
		}
		s, err := schedule.Normalize(schedule.Spec{Type: m.Type, Interval: m.Interval, At: m.At, Days: m.Days,
			Day: m.Day, Expr: m.Expr, Timezone: m.Timezone,
			Within: m.Within, MinInterval: m.MinInterval, Anchor: m.Anchor, RetryAfter: m.RetryAfter})
		if err != nil {
			return fmt.Errorf("schedule: %w", err)
		}
		f.spec, f.source = s, ""
		return nil
	}
	return fmt.Errorf("schedule: line %d: give a string such as \"0 9 * * *\", or a mapping with a type", n.Line)
}

func (f *fileSchedule) MarshalYAML() (any, error) {
	if f.source != "" {
		return f.source, nil
	}
	s := f.spec
	return scheduleMapping{Type: s.Type, Interval: s.Interval, At: s.At, Days: s.Days, Day: s.Day, Expr: s.Expr,
		Timezone: s.Timezone, Within: s.Within, MinInterval: s.MinInterval, Anchor: s.Anchor, RetryAfter: s.RetryAfter}, nil
}

// stringList is a list of strings, which a file may write as one string
// when it has one item: at: "09:00".
type stringList []string

func (l *stringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = []string{n.Value}
		return nil
	}
	var v []string
	if err := n.Decode(&v); err != nil {
		return err
	}
	*l = v
	return nil
}

// MarshalYAML writes a list on one line: [mon, thu].
func (l stringList) MarshalYAML() (any, error) {
	if len(l) == 1 {
		return l[0], nil
	}
	var n yaml.Node
	if err := n.Encode([]string(l)); err != nil {
		return nil, err
	}
	n.Style = yaml.FlowStyle
	return &n, nil
}

// toolsOf is the tools of a file: nil when it leaves them out, an empty
// slice for "tools: []".
func toolsOf(p *[]string) []string {
	if p == nil {
		return nil
	}
	if *p == nil {
		return []string{}
	}
	return *p
}

// toolsPtr is the tools of a job as a file writes them: left out when nil.
func toolsPtr(t []string) *[]string {
	if t == nil {
		return nil
	}
	return &t
}

// notifyOf is the notify of a job as a file writes it: false for a quiet
// job, left out otherwise.
func notifyOf(j *store.Job) *bool {
	if !j.Quiet {
		return nil
	}
	f := false
	return &f
}
