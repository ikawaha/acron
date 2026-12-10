package main

import (
	"context"
	"flag"
	"fmt"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/config"
)

// cmdToolErrors lists the calls of tools that failed in prompt runs: the
// calls that failed in the most runs, or with -l each failed call, the
// latest first.
func cmdToolErrors(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("tool-errors", flag.ContinueOnError)
	job := fs.String("job", "", "only the calls of the runs of this job")
	tool := fs.String("tool", "", "only the calls of this tool, such as Bash")
	since := fs.String("since", "", "only the calls of this last while, such as 24h")
	each := fs.Bool("l", false, "list each failed call, the latest first, instead of the calls that failed most")
	n := fs.Int("n", 50, "how many failed calls with -l (at most 200)")
	before := fs.Int64("before", 0, "with -l, the calls older than this ID: the next page")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p := &genjobs.ListToolErrorsPayload{Limit: *n}
	if *job != "" {
		p.Job = job
	}
	if *tool != "" {
		p.Tool = tool
	}
	if *since != "" {
		p.Since = since
	}
	if *before != 0 {
		p.Before = before
	}
	c, err := newClient(cfg)
	if err != nil {
		return err
	}
	list, err := c.ListToolErrors(context.Background(), p)
	if err != nil {
		return explain(err)
	}
	allTools := ""
	if *tool != "" {
		allTools = " (calls of all tools)"
	}
	fmt.Fprintf(stdout, "%d of %d tool calls failed in %d prompt runs%s\n", list.FailedToolCalls, list.ToolCalls, list.Runs, allTools)
	if *each {
		if len(list.Errors) == 0 {
			return nil
		}
		rows := [][]string{{"ID", "AT", "JOB", "RUN", "CALL", "ERROR"}}
		for _, e := range list.Errors {
			run := fmt.Sprint(e.RunID)
			if e.Item != nil {
				run += " " + *e.Item
			}
			rows = append(rows, []string{fmt.Sprint(e.ID), shortTime(e.At), e.Job, run, clipText(e.Call, 60), clipText(e.Message, 80)})
		}
		fmt.Fprintln(stdout)
		printTable(rows)
		if list.NextBefore != nil {
			fmt.Fprintf(stdout, "(%d of %d; the older ones: tool-errors -l -before %d)\n", len(list.Errors), list.Total, *list.NextBefore)
		}
		return nil
	}
	if len(list.Calls) == 0 {
		return nil
	}
	rows := [][]string{{"RUNS", "TIMES", "LAST", "JOB", "CALL", "LAST ERROR"}}
	for _, k := range list.Calls {
		rows = append(rows, []string{fmt.Sprint(k.Runs), fmt.Sprint(k.Count), shortTime(k.LastAt), k.Job, clipText(k.Call, 60), clipText(k.LastMessage, 80)})
	}
	fmt.Fprintln(stdout)
	printTable(rows)
	return nil
}

// clipText cuts s to n runes, with an ellipsis.
func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
