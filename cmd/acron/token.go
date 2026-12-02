package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ikawaha/acron/internal/config"
	"github.com/ikawaha/acron/internal/localsock"
)

// cmdToken manages the API keys of the clients of a server, over the socket
// (on the machine of the daemon only):
//
//	token create [-role read|write] <name>   makes a key and prints it once
//	token ls                                 lists the keys
//	token rm <name>                          removes a key
func cmdToken(cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: acron token create [-role read|write] <name> | token ls | token rm <name>")
	}
	if !localsock.Supported {
		return fmt.Errorf("the API keys are managed over the socket of the daemon, which this system does not have")
	}
	do, err := socketCaller(cfg)
	if err != nil {
		return err
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("token create", flag.ContinueOnError)
		role := fs.String("role", "read", "read (sees) or write (also changes and runs)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: acron token create [-role read|write] <name>")
		}
		b, code, err := do(http.MethodPost, "/local/keys", map[string]string{"name": fs.Arg(0), "role": *role})
		if err != nil {
			return err
		}
		if code != http.StatusCreated {
			return fmt.Errorf("create the key: %s", strings.TrimSpace(string(b)))
		}
		var res struct{ Name, Role, Key string }
		if err := json.Unmarshal(b, &res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "created the API key %s (%s); it is shown only now:\n%s\n\nsend it as Authorization: Bearer <key>\n", res.Name, res.Role, res.Key)
		return nil
	case "ls":
		b, code, err := do(http.MethodGet, "/local/keys", nil)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("list the keys: %s", strings.TrimSpace(string(b)))
		}
		var res struct {
			Keys []struct {
				Name       string     `json:"name"`
				Role       string     `json:"role"`
				CreatedAt  time.Time  `json:"created_at"`
				LastUsedAt *time.Time `json:"last_used_at"`
			} `json:"keys"`
		}
		if err := json.Unmarshal(b, &res); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tROLE\tCREATED\tLAST USED")
		for _, k := range res.Keys {
			last := "-"
			if k.LastUsedAt != nil {
				last = k.LastUsedAt.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Name, k.Role, k.CreatedAt.Local().Format("2006-01-02 15:04"), last)
		}
		return tw.Flush()
	case "rm":
		if len(args) != 2 {
			return fmt.Errorf("usage: acron token rm <name>")
		}
		b, code, err := do(http.MethodDelete, "/local/keys/"+url.PathEscape(args[1]), nil)
		if err != nil {
			return err
		}
		if code != http.StatusNoContent {
			return fmt.Errorf("remove the key: %s", strings.TrimSpace(string(b)))
		}
		fmt.Fprintf(stdout, "removed the API key %s\n", args[1])
		return nil
	}
	return fmt.Errorf("usage: acron token create [-role read|write] <name> | token ls | token rm <name>")
}

// socketCaller sends requests to the daemon over its socket: do returns the
// body and the status of the response.
func socketCaller(cfg *config.Config) (do func(method, path string, body any) ([]byte, int, error), err error) {
	doer, host, err := daemonHTTP(cfg, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return func(method, path string, body any) ([]byte, int, error) {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, "http://"+host+path, r)
		if err != nil {
			return nil, 0, err
		}
		res, err := doer.Do(req)
		if err != nil {
			return nil, 0, explain(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return b, res.StatusCode, err
	}, nil
}
