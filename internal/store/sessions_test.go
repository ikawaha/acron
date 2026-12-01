package store

import (
	"context"
	"testing"
	"time"
)

func TestSessions(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	now := time.Unix(1_800_000_000, 0)
	if err := st.CreateSession(ctx, "a", "", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if exp, _, ok, err := st.Session(ctx, "a", now); err != nil || !ok || !exp.Equal(now.Add(time.Hour)) {
		t.Errorf("a: %v %v %v", exp, ok, err)
	}
	if _, _, ok, _ := st.Session(ctx, "a", now.Add(time.Hour)); ok {
		t.Error("an expired session")
	}
	if _, _, ok, _ := st.Session(ctx, "nope", now); ok {
		t.Error("an unknown session")
	}
	if err := st.ExtendSession(ctx, "a", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := st.Session(ctx, "a", now.Add(time.Hour)); !ok {
		t.Error("not extended")
	}
	// A new session forgets the expired ones.
	st.CreateSession(ctx, "old", "", now.Add(-2*time.Hour), now.Add(-time.Hour))
	st.CreateSession(ctx, "b", "", now, now.Add(time.Hour))
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 2 {
		t.Errorf("%d sessions, want a and b", n)
	}
	if err := st.DeleteSession(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := st.Session(ctx, "b", now); ok {
		t.Error("b after logout")
	}
	st.CreateSession(ctx, "c", "", now, now.Add(time.Hour))
	if n, err := st.DeleteSessions(ctx, now); err != nil || n != 2 {
		t.Errorf("deleted %d, %v", n, err)
	}
	if _, _, ok, _ := st.Session(ctx, "a", now); ok {
		t.Error("a after deleting all")
	}
	// A login with the OIDC provider keeps whose it is.
	if err := st.CreateSession(ctx, "p", "alice@example.com", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, email, ok, err := st.Session(ctx, "p", now); err != nil || !ok || email != "alice@example.com" {
		t.Errorf("the person of a session: %q %v %v", email, ok, err)
	}
}
