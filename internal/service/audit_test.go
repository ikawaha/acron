package service

import (
	"context"
	"testing"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// The record of operations comes the newest first, by target and in pages:
// 50 entries when the limit is left out or not positive, 500 at most.
func TestAudit(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	s, st := newTestService(t, now)
	ctx := context.Background()
	for i, target := range []string{"job:a", "job:b", "job:a", "group:g"} {
		if err := st.AddAudit(ctx, &store.AuditEntry{At: now.Add(time.Duration(i) * time.Minute), Kind: "key", Name: "ci", Role: "write", Action: "run_job", Target: target, Status: 202}); err != nil {
			t.Fatal(err)
		}
	}
	ptr := func(v int) *int { return &v }
	list := func(p *genjobs.AuditPayload) []*genjobs.AuditEntry {
		t.Helper()
		res, err := s.Audit(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return res.Entries
	}
	all := list(&genjobs.AuditPayload{})
	if len(all) != 4 {
		t.Fatalf("all: %d", len(all))
	}
	if at, err := time.Parse(time.RFC3339Nano, all[0].At); err != nil || !at.Equal(now.Add(3*time.Minute)) || all[0].Target != "group:g" || all[0].Status != 202 || all[0].Name != "ci" {
		t.Fatalf("all: %+v", all[0])
	}
	if got := list(&genjobs.AuditPayload{Limit: ptr(2)}); len(got) != 2 || got[0].ID != all[0].ID {
		t.Errorf("limit 2: %d", len(got))
	}
	if got := list(&genjobs.AuditPayload{Limit: ptr(0)}); len(got) != 4 {
		t.Errorf("limit 0 is the default: %d", len(got))
	}
	if got := list(&genjobs.AuditPayload{Limit: ptr(2), Before: &all[1].ID}); len(got) != 2 || got[0].ID != all[2].ID {
		t.Errorf("before: %d", len(got))
	}
	target := "job:a"
	if got := list(&genjobs.AuditPayload{Target: &target}); len(got) != 2 {
		t.Errorf("target: %d", len(got))
	}
}
