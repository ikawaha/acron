package main

import (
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

const oauthUsage = "usage: acron oauth ls | oauth rm [-email address] [-client id] [family]"

// cmdOAuth manages the authorizations the MCP clients (Claude Code and the
// like) hold for the people, when acron is the authorization server of its
// MCP (server.oidc), over the socket (on the machine of the daemon only):
//
//	oauth ls                                       lists them: a family of tokens each
//	oauth rm [-email address] [-client id] [family] takes back those matching
func cmdOAuth(cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", oauthUsage)
	}
	if !localsock.Supported {
		return fmt.Errorf("the authorizations are managed over the socket of the daemon, which this system does not have")
	}
	switch args[0] {
	case "ls":
		if len(args) != 1 {
			return fmt.Errorf("%s", oauthUsage)
		}
		do, err := socketCaller(cfg)
		if err != nil {
			return err
		}
		b, code, err := do(http.MethodGet, "/local/oauth", nil)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("list the authorizations: %s", strings.TrimSpace(string(b)))
		}
		return printOAuthFamilies(stdout, b)
	case "rm":
		q, err := oauthRevokeQuery(args[1:])
		if err != nil {
			return err
		}
		do, err := socketCaller(cfg)
		if err != nil {
			return err
		}
		b, code, err := do(http.MethodDelete, "/local/oauth?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("take back the authorizations: %s", strings.TrimSpace(string(b)))
		}
		var res struct {
			Families int `json:"families"`
		}
		if err := json.Unmarshal(b, &res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "took back %d authorization(s)", res.Families)
		if q.Get("family") == "" {
			fmt.Fprint(stdout, ", and the consents: the client asks again")
		}
		fmt.Fprintln(stdout)
		return nil
	}
	return fmt.Errorf("%s", oauthUsage)
}

// oauthRevokeQuery reads the arguments of oauth rm: one of the person, the
// client and the family at least.
func oauthRevokeQuery(args []string) (url.Values, error) {
	fs := flag.NewFlagSet("oauth rm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	email := fs.String("email", "", "the person (e-mail address): all their authorizations")
	client := fs.String("client", "", "the client ID: all its authorizations")
	if err := fs.Parse(args); err != nil {
		return nil, fmt.Errorf("%s: %w", oauthUsage, err)
	}
	if fs.NArg() > 1 {
		return nil, fmt.Errorf("%s", oauthUsage)
	}
	q := url.Values{}
	for k, v := range map[string]string{"email": *email, "client": *client, "family": fs.Arg(0)} {
		if v = strings.TrimSpace(v); v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return nil, fmt.Errorf("give -email, -client or a family (acron oauth ls)\n%s", oauthUsage)
	}
	return q, nil
}

func printOAuthFamilies(w io.Writer, body []byte) error {
	var res struct {
		Families []struct {
			Family      string    `json:"family"`
			Email       string    `json:"email"`
			ClientID    string    `json:"client_id"`
			ClientName  string    `json:"client_name"`
			Scope       string    `json:"scope"`
			Resource    string    `json:"resource"`
			RefreshedAt time.Time `json:"refreshed_at"`
			ExpiresAt   time.Time `json:"expires_at"`
		} `json:"families"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PERSON\tCLIENT\tFOR\tSCOPE\tREFRESHED\tEXPIRES\tFAMILY")
	for _, f := range res.Families {
		client := f.ClientID
		if f.ClientName != "" {
			client = f.ClientName + " (" + f.ClientID + ")"
		}
		expires := "-"
		if !f.ExpiresAt.IsZero() {
			expires = f.ExpiresAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Email, client, f.Resource, strings.TrimPrefix(f.Scope, "acron:"),
			f.RefreshedAt.Local().Format("2006-01-02 15:04"), expires, f.Family)
	}
	return tw.Flush()
}
