package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/github"
	"github.com/Mattemagikern/awac/internal/state"
)

func TestBadConfigKeepsPreviousSettings(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("modes: [authored]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := New(cfgPath, cfg, github.New(""), store)

	if err := os.WriteFile(cfgPath, []byte("modes: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = d.doPoll(context.Background())
	if !errors.Is(err, github.ErrNoToken) {
		t.Fatalf("scan should continue past the config error and stop at auth, got %v", err)
	}
	if got := d.config().Modes; len(got) != 1 || got[0] != config.ModeAuthored {
		t.Fatalf("previous config should be kept, got modes %v", got)
	}
	snap := d.Snapshot()
	if snap.ConfigError == "" || snap.Kind() != api.KindError || !strings.Contains(snap.Status, "config error") {
		t.Fatalf("snapshot should report the config error: %+v", snap)
	}

	if err := os.WriteFile(cfgPath, []byte("modes: [authored, mentions]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.doPoll(context.Background())
	if d.Snapshot().ConfigError != "" || len(d.config().Modes) != 2 {
		t.Fatal("fixed config should clear the error and apply")
	}
}

func TestNoTokenMessage(t *testing.T) {
	d := &Daemon{gh: github.New("")}
	msg := d.describe(errors.Join(errors.New("x"), github.ErrNoToken))
	if !strings.Contains(msg, "gh auth login") {
		t.Fatalf("got %q", msg)
	}
}
