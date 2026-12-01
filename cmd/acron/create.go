package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"go.yaml.in/yaml/v3"
	goahttp "goa.design/goa/v3/http"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/catalog"
	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/service"
	"github.com/ikawaha/acron/internal/store"
)

// cmdCreate creates a job, from flags or from a file in the form of a job
// file, through the daemon: it checks the job as create_job does, and tells
// its schedule in words and its next runs.
func cmdCreate(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	file := fs.String("f", "", "read the job from this file, in the form of a job file (- for stdin)")
	sched := fs.String("schedule", "", "when the job runs, such as \"daily 03:00\", \"every 30m\", \"weekdays 09:00\", \"within 1h\" or a cron expression")
	command := fs.String("command", "", "the shell command the job runs")
	prompt := fs.String("prompt", "", "the prompt the job runs with claude -p")
	workdir := fs.String("workdir", "", "the directory the job runs in (default: the current directory)")
	desc := fs.String("description", "", "what the job does")
	tags := fs.String("tag", "", "tags of the job, comma separated")
	groups := fs.String("group", "", "groups of the job, comma separated")
	timeout := fs.String("timeout", "", "stop a run after this long, in whole minutes, such as 30m or 2h (default 30m)")
	allowed := fs.String("allowed-tools", "", "prompt: tools the run may use without asking, comma separated, such as Read,Bash(git log:*)")
	notifyOn := fs.String("notify-on", "", "tell of the runs besides the failures, comma separated: started, finished")
	paused := fs.Bool("paused", false, "create the job paused")
	rest, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return errors.New("give one job name")
	}
	name := ""
	if len(rest) == 1 {
		name = rest[0]
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	var b []byte
	if *file != "" {
		var other []string
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "f" && f.Name != "paused" {
				other = append(other, "-"+f.Name)
			}
		})
		if len(other) > 0 {
			return fmt.Errorf("%s: with -f, give the job in the file", strings.Join(other, ", "))
		}
		if *file == "-" {
			if name == "" {
				return errors.New("give the name of the job read from stdin: acron create -f - <name>")
			}
			b, err = io.ReadAll(io.LimitReader(os.Stdin, maxJobFile+1))
			if err == nil && len(b) > maxJobFile {
				return fmt.Errorf("the job read from stdin is longer than %d bytes", maxJobFile)
			}
		} else {
			if name == "" {
				name = strings.TrimSuffix(filepath.Base(*file), catalog.Ext)
			}
			b, err = os.ReadFile(*file)
		}
		if err != nil {
			return err
		}
	} else {
		if name == "" {
			return errors.New("give the name of the job: acron create [flags] <name>")
		}
		if *sched == "" {
			return errors.New("give the schedule with -schedule, such as -schedule \"daily 03:00\"")
		}
		if (*command == "") == (*prompt == "") {
			return errors.New("give the command with -command, or the prompt with -prompt")
		}
		if b, err = flagsFile(*sched, *command, *prompt, *workdir, *desc, *tags, *groups, *timeout, *allowed, *notifyOn); err != nil {
			return err
		}
	}
	j, err := readJob(name, b, cwd)
	if err != nil {
		return err
	}

	enc := goahttp.RequestEncoder
	if j.Tools != nil && len(j.Tools) == 0 {
		enc = noToolsEncoder
	}
	c, err := newClientWith(cfg, enc)
	if err != nil {
		return err
	}
	res, err := c.Create(context.Background(), service.SpecOf(j, *paused))
	if err != nil {
		return explain(err)
	}
	printCreated(res, filepath.Join(cfg.JobsDir(), name+catalog.Ext))
	return nil
}

// maxJobFile is the longest job create reads from stdin.
const maxJobFile = 1 << 20

// flagsFile is the job file of the flags of create.
func flagsFile(sched, command, prompt, workdir, desc, tags, groups, timeout, allowed, notifyOn string) ([]byte, error) {
	m := map[string]any{"schedule": sched, "workdir": workdir}
	if command != "" {
		m["kind"], m["command"] = store.KindCommand, command
	} else {
		m["kind"], m["prompt"] = store.KindPrompt, prompt
	}
	if allowed != "" {
		if command != "" {
			return nil, errors.New("-allowed-tools: only a prompt job takes it, not a command job")
		}
		m["allowed_tools"] = splitList(allowed)
	}
	for k, v := range map[string]string{"description": desc, "timeout": timeout} {
		if v != "" {
			m[k] = v
		}
	}
	for k, v := range map[string]string{"tags": tags, "groups": groups, "notify_on": notifyOn} {
		if v != "" {
			m[k] = splitList(v)
		}
	}
	return yaml.Marshal(m)
}

// splitList splits a comma separated list, leaving out the empty items.
func splitList(v string) []string {
	var l []string
	for s := range strings.SplitSeq(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			l = append(l, s)
		}
	}
	return l
}

// readJob reads the job file b of the job name, as the daemon reads it. A
// workdir it leaves out is cwd, and a relative one is from cwd.
func readJob(name string, b []byte, cwd string) (*store.Job, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("give the job as a mapping of its fields, as a job file does")
	}
	m := doc.Content[0]
	found := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k, v := m.Content[i], m.Content[i+1]; k.Value == "workdir" && v.Kind == yaml.ScalarNode {
			found = true
			switch {
			case v.Value == "":
				v.Value = cwd
			case !filepath.IsAbs(v.Value):
				v.Value = filepath.Join(cwd, v.Value)
			}
		}
	}
	if !found {
		m.Content = append(m.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "workdir"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: cwd})
	}
	b, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, err
	}
	return catalog.Decode(name, b)
}

// noToolsEncoder encodes the body of create with "tools": [], which the
// generated client leaves out when it is empty: an empty list is no
// built-in tools, and no list is the default set.
func noToolsEncoder(r *http.Request) goahttp.Encoder {
	return encoderFunc(func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		m["tools"] = []string{}
		return goahttp.RequestEncoder(r).Encode(m)
	})
}

type encoderFunc func(any) error

func (f encoderFunc) Encode(v any) error { return f(v) }

// printCreated tells what create made.
func printCreated(j *genjobs.Job, path string) {
	fmt.Fprintf(stdout, "created %s (%s)\n", j.Name, path)
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "schedule\t%s\n", j.ScheduleText)
	for i, t := range j.NextRuns {
		label := ""
		if i == 0 {
			label = "next"
		}
		fmt.Fprintf(w, "%s\t%s\n", label, shortTime(t))
	}
	if !j.Enabled {
		fmt.Fprintf(w, "state\tpaused: `acron resume %s` runs it on schedule\n", j.Name)
	}
	for _, warn := range j.Warnings {
		fmt.Fprintf(w, "warning\t%s\n", warn)
	}
	w.Flush()
}

// parseInterspersed parses the flags of fs in args, before and after the
// other arguments, which it returns: acron create backup -schedule ...
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return rest, nil
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
}
