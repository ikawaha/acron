package store

import (
	"context"
	"testing"
	"time"
)

func TestAudit(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	for i, e := range []AuditEntry{
		{Kind: "user", Name: "alice@example.com", Role: RoleWrite, Action: "run_job", Target: "job:a", Status: 200},
		{Kind: "key", Name: "ci", Role: RoleWrite, Action: "POST /api/jobs/b/pause", Target: "job:b", Status: 200},
		{Kind: "key", Name: "monitor", Role: RoleRead, Action: "run_job", Target: "job:a", Status: 403},
	} {
		e.At = now.Add(time.Duration(i) * time.Minute)
		if err := st.AddAudit(ctx, &e); err != nil || e.ID == 0 {
			t.Fatalf("add: %v %d", err, e.ID)
		}
	}
	all, err := st.Audit(ctx, "", 0, 10)
	if err != nil || len(all) != 3 || all[0].Name != "monitor" || all[0].Status != 403 || !all[2].At.Equal(now) {
		t.Fatalf("all: %+v, %v", all, err)
	}
	a, _ := st.Audit(ctx, "job:a", 0, 10)
	if len(a) != 2 || a[1].Name != "alice@example.com" {
		t.Errorf("job:a: %+v", a)
	}
	older, _ := st.Audit(ctx, "", all[0].ID, 1)
	if len(older) != 1 || older[0].Name != "ci" {
		t.Errorf("before: %+v", older)
	}
}
