package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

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
	q := url.Values{"limit": {strconv.Itoa(*n)}}
	switch {
	case *job != "":
		q.Set("target", "job:"+*job)
	case *group != "":
		q.Set("target", "group:"+*group)
	}
	doer, host, err := daemonHTTP(cfg, 30*time.Second)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+host+"/audit?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := doer.Do(req)
	if err != nil {
		return explain(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("read the audit: %s", strings.TrimSpace(string(b)))
	}
	var body struct {
		Entries []struct {
			At     time.Time `json:"at"`
			Kind   string    `json:"kind"`
			Name   string    `json:"name"`
			Role   string    `json:"role"`
			Action string    `json:"action"`
			Target string    `json:"target"`
			Status int       `json:"status"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tWHO\tACTION\tTARGET\tSTATUS")
	for _, e := range body.Entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\n", e.At.Local().Format("2006-01-02 15:04:05"), e.Kind+":"+e.Name, e.Action, e.Target, e.Status)
	}
	return tw.Flush()
}
