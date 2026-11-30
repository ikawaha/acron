package service

import (
	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// toSandbox describes the sandbox of a job; nil for none.
func toSandbox(s *store.Sandbox) *genjobs.Sandbox {
	if s == nil {
		return nil
	}
	res := &genjobs.Sandbox{Read: s.Read, Write: s.Write, Network: s.Network}
	if s.AllowBash {
		res.AllowBash = &s.AllowBash
	}
	return res
}

// fromSandbox reads a sandbox from a client; nil for none. The job checks
// its places and hosts.
func fromSandbox(p *genjobs.Sandbox) *store.Sandbox {
	if p == nil {
		return nil
	}
	return &store.Sandbox{Read: p.Read, Write: p.Write, Network: p.Network, AllowBash: p.AllowBash != nil && *p.AllowBash}
}
