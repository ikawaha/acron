package main

import (
	"context"
	"flag"
	"fmt"
	"text/tabwriter"
	"time"

	genlocal "github.com/ikawaha/acron/gen/local"
	"github.com/ikawaha/acron/internal/config"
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
	c, err := newLocalClient(cfg, 30*time.Second)
	if err != nil {
		return err
	}
	ctx := context.Background()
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
		res, err := c.CreateKey(ctx, &genlocal.CreateKeyPayload{Name: fs.Arg(0), Role: *role})
		if err != nil {
			return fmt.Errorf("create the key: %w", explain(err))
		}
		fmt.Fprintf(stdout, "created the API key %s (%s); it is shown only now:\n%s\n\nsend it as Authorization: Bearer <key>\n", res.Name, res.Role, res.Key)
		return nil
	case "ls":
		res, err := c.ListKeys(ctx)
		if err != nil {
			return fmt.Errorf("list the keys: %w", explain(err))
		}
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tROLE\tCREATED\tLAST USED")
		for _, k := range res.Keys {
			last := "-"
			if k.LastUsedAt != nil {
				last = localMinute(*k.LastUsedAt)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Name, k.Role, localMinute(k.CreatedAt), last)
		}
		return tw.Flush()
	case "rm":
		if len(args) != 2 {
			return fmt.Errorf("usage: acron token rm <name>")
		}
		if err := c.DeleteKey(ctx, &genlocal.DeleteKeyPayload{Name: args[1]}); err != nil {
			return fmt.Errorf("remove the key: %w", explain(err))
		}
		fmt.Fprintf(stdout, "removed the API key %s\n", args[1])
		return nil
	}
	return fmt.Errorf("usage: acron token create [-role read|write] <name> | token ls | token rm <name>")
}

// localMinute is the time t (RFC 3339) in the local zone, to the minute; t
// as it is when it is not a time.
func localMinute(t string) string {
	v, err := time.Parse(time.RFC3339Nano, t)
	if err != nil {
		return t
	}
	return v.Local().Format("2006-01-02 15:04")
}
