package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/config"
)

// cmdEvents lists the latest events.
func cmdEvents(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	n := fs.Int("n", 20, "how many of the latest events")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	list, err := c.ListEvents(context.Background(), &genjobs.ListEventsPayload{Limit: *n})
	if err != nil {
		return explain(err)
	}
	if len(list.Events) == 0 {
		fmt.Fprintln(stdout, "no events")
		return nil
	}
	rows := [][]string{{"ID", "AT", "JOB", "EVENT", "ERROR"}}
	for _, e := range list.Events {
		msg := ""
		// The text of these tells their error, which acron wrote.
		if e.Error != nil && e.Kind != "blocked" && e.Kind != "slow" {
			msg = firstLineOf(*e.Error)
		}
		job := e.Job
		if job == "" {
			job = "-"
		}
		rows = append(rows, []string{fmt.Sprint(e.ID), shortTime(e.At), job, e.Text, msg})
	}
	printTable(rows)
	return nil
}

func firstLineOf(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
