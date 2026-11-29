package store

import (
	"context"
	"testing"
	"time"
)

func TestAPIKeys(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	if err := st.CreateAPIKey(ctx, "monitor", RoleRead, "h1", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAPIKey(ctx, "ci", RoleWrite, "h2", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAPIKey(ctx, "monitor", RoleWrite, "h3", now); err != ErrKeyExists {
		t.Errorf("a second key of a name: %v", err)
	}
	name, role, ok, err := st.APIKeyRole(ctx, "h1", now.Add(time.Hour))
	if err != nil || !ok || name != "monitor" || role != RoleRead {
		t.Errorf("role of h1: %s %s %v %v", name, role, ok, err)
	}
	if _, _, ok, err := st.APIKeyRole(ctx, "nope", now); ok || err != nil {
		t.Errorf("an unknown hash: %v %v", ok, err)
	}
	keys, err := st.APIKeys(ctx)
	if err != nil || len(keys) != 2 || keys[0].Name != "ci" || keys[1].LastUsedAt == nil || !keys[1].LastUsedAt.Equal(now.Add(time.Hour)) || keys[0].LastUsedAt != nil {
		t.Errorf("keys: %+v, %v", keys, err)
	}
	if ok, err := st.DeleteAPIKey(ctx, "monitor"); !ok || err != nil {
		t.Errorf("delete: %v %v", ok, err)
	}
	if _, _, ok, _ := st.APIKeyRole(ctx, "h1", now); ok {
		t.Error("a deleted key still works")
	}
	if ok, _ := st.DeleteAPIKey(ctx, "monitor"); ok {
		t.Error("deleted twice")
	}
}
