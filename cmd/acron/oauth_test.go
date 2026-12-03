package main

import (
	"bytes"
	"strings"
	"testing"

	genlocal "github.com/ikawaha/acron/gen/local"
)

func TestOAuthRevokeQuery(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string // the query, or the error
	}{
		{[]string{"-email", "a@example.com"}, "email=a@example.com"},
		{[]string{"-client", "acron_client_1", "-email", "a@example.com"}, "client=acron_client_1 email=a@example.com"},
		{[]string{"0a1b"}, "family=0a1b"},
		{nil, "give -email, -client or a family"},
		{[]string{"-email", " "}, "give -email, -client or a family"},
		{[]string{"a", "b"}, "usage: acron oauth"},
		{[]string{"-x"}, "usage: acron oauth"},
	} {
		p, err := oauthRevokeQuery(tc.args)
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			var parts []string
			for _, kv := range []struct {
				k string
				v *string
			}{{"client", p.Client}, {"email", p.Email}, {"family", p.Family}} {
				if kv.v != nil {
					parts = append(parts, kv.k+"="+*kv.v)
				}
			}
			got = strings.Join(parts, " ")
		}
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestPrintOAuthFamilies(t *testing.T) {
	var out bytes.Buffer
	err := printOAuthFamilies(&out, []*genlocal.OAuthFamily{
		{Family: "f1", Email: "a@example.com", ClientID: "acron_client_1", ClientName: "Claude Code", Scope: "acron:write", RefreshedAt: "2026-12-01T10:00:00Z", ExpiresAt: "2026-12-31T10:00:00Z"},
		{Family: "f2", Email: "b@example.com", ClientID: "acron_client_2", ClientName: "", Scope: "acron:read", RefreshedAt: "2026-12-01T10:00:00Z", ExpiresAt: "0001-01-01T00:00:00Z"}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "PERSON") ||
		!strings.Contains(lines[1], "Claude Code (acron_client_1)") || !strings.Contains(lines[1], "write") || !strings.HasSuffix(lines[1], "f1") ||
		!strings.Contains(lines[2], "acron_client_2") || !strings.Contains(lines[2], " - ") {
		t.Errorf("printed:\n%s", out.String())
	}
}
