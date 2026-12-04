package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRepoAllowed(t *testing.T) {
	c := Config{Repos: Repos{Allow: []string{"myorg", "Other/*"}, Deny: []string{"myorg/legacy-*"}}}
	cases := map[string]bool{
		"myorg/app":        true,
		"MyOrg/App":        true,
		"myorg/legacy-api": false,
		"other/x":          true,
		"stranger/x":       false,
	}
	for repo, want := range cases {
		if got := c.RepoAllowed(repo); got != want {
			t.Errorf("%s: got %v", repo, got)
		}
	}
	if !(&Config{}).RepoAllowed("any/thing") {
		t.Error("empty allow list should allow everything")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "awac", "config.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval() != 3*time.Minute || len(cfg.Modes) != len(AllModes) {
		t.Fatalf("defaults: %+v", cfg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("default config should be written")
	}

	for name, body := range map[string]string{
		"bad yaml":   "modes: [",
		"bad mode":   "modes: [nope]",
		"bad anchor": "widget: {anchor: middle}",
		"bad poll":   "poll_interval: soon",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	if err := os.WriteFile(path, []byte("poll_interval: 10s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval() != time.Minute {
		t.Errorf("interval should be clamped to 1m, got %v", cfg.Interval())
	}
}
