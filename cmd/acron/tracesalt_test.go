package main

import (
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ikawaha/acron/internal/store"
	"github.com/ikawaha/acron/internal/telemetry"
)

// The value the traces follow from is made at the first start and kept: the
// starts after get it again.
func TestTraceSalt(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "acron.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := traceSalt(ctx, st, log)
	b := traceSalt(ctx, st, log)
	if len(a) != telemetry.SaltSize || hex.EncodeToString(a) != hex.EncodeToString(b) {
		t.Errorf("salts %x, %x", a, b)
	}
	if v, _ := st.Setting(ctx, store.SettingTraceSalt); v != hex.EncodeToString(a) {
		t.Errorf("kept %q, want %x", v, a)
	}
	// A value that is not one is made again.
	if err := st.SetSetting(ctx, store.SettingTraceSalt, "nope"); err != nil {
		t.Fatal(err)
	}
	if c := traceSalt(ctx, st, log); len(c) != telemetry.SaltSize || hex.EncodeToString(c) == hex.EncodeToString(a) {
		t.Errorf("salt after a bad value: %x", c)
	}
}
