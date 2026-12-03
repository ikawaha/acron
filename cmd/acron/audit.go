package main

import (
	"context"
	"flag"
	"fmt"
	"text/tabwriter"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/config"
)

// cmdAudit lists the operations that changed or ran something, the newest
// first: who (the person, the API key, the token, the socket), what, on
// what, when and how it ended.
func cmdAudit(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	job := fs.String("job", "", "only the operations on this job")
	group := fs.String("group", "", "only the operations on this group")
	n := fs.Int("n", 50, "how many (at most 500)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p := &genjobs.AuditPayload{Limit: n}
	switch {
	case *job != "":
		t := "job:" + *job
		p.Target = &t
	case *group != "":
		t := "group:" + *group
		p.Target = &t
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	list, err := c.Audit(context.Background(), p)
	if err != nil {
		return explain(err)
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tWHO\tACTION\tTARGET\tSTATUS")
	for _, e := range list.Entries {
		at := e.At
		if t, err := time.Parse(time.RFC3339Nano, e.At); err == nil {
			at = t.Local().Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\n", at, e.Kind+":"+e.Name, e.Action, e.Target, e.Status)
	}
	return tw.Flush()
}
