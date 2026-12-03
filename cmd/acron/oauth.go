package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	genlocal "github.com/ikawaha/acron/gen/local"
	"github.com/ikawaha/acron/internal/config"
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
	switch args[0] {
	case "ls":
		if len(args) != 1 {
			return fmt.Errorf("%s", oauthUsage)
		}
		c, err := newLocalClient(cfg, 30*time.Second)
		if err != nil {
			return err
		}
		res, err := c.ListOauth(context.Background())
		if err != nil {
			return fmt.Errorf("list the authorizations: %w", explain(err))
		}
		return printOAuthFamilies(stdout, res.Families)
	case "rm":
		p, err := oauthRevokeQuery(args[1:])
		if err != nil {
			return err
		}
		c, err := newLocalClient(cfg, 30*time.Second)
		if err != nil {
			return err
		}
		res, err := c.RevokeOauth(context.Background(), p)
		if err != nil {
			return fmt.Errorf("take back the authorizations: %w", explain(err))
		}
		fmt.Fprintf(stdout, "took back %d authorization(s)", res.Families)
		if p.Family == nil {
			fmt.Fprint(stdout, ", and the consents: the client asks again")
		}
		fmt.Fprintln(stdout)
		return nil
	}
	return fmt.Errorf("%s", oauthUsage)
}

// oauthRevokeQuery reads the arguments of oauth rm: one of the person, the
// client and the family at least.
func oauthRevokeQuery(args []string) (*genlocal.RevokeOauthPayload, error) {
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
	given := func(v string) *string {
		if v = strings.TrimSpace(v); v != "" {
			return &v
		}
		return nil
	}
	p := &genlocal.RevokeOauthPayload{Email: given(*email), Client: given(*client), Family: given(fs.Arg(0))}
	if p.Email == nil && p.Client == nil && p.Family == nil {
		return nil, fmt.Errorf("give -email, -client or a family (acron oauth ls)\n%s", oauthUsage)
	}
	return p, nil
}

func printOAuthFamilies(w io.Writer, families []*genlocal.OAuthFamily) error {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PERSON\tCLIENT\tFOR\tSCOPE\tREFRESHED\tEXPIRES\tFAMILY")
	for _, f := range families {
		client := f.ClientID
		if f.ClientName != "" {
			client = f.ClientName + " (" + f.ClientID + ")"
		}
		expires := "-"
		if t, err := time.Parse(time.RFC3339Nano, f.ExpiresAt); err == nil && !t.IsZero() {
			expires = localMinute(f.ExpiresAt)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Email, client, f.Resource, strings.TrimPrefix(f.Scope, "acron:"),
			localMinute(f.RefreshedAt), expires, f.Family)
	}
	return tw.Flush()
}
