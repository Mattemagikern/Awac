package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	ModeAuthored        = "authored"
	ModeAssigned        = "assigned"
	ModeReviewRequested = "review_requested"
	ModeMentions        = "mentions"
	ModeIssues          = "issues"
)

var AllModes = []string{ModeAuthored, ModeAssigned, ModeReviewRequested, ModeMentions, ModeIssues}

const minPollInterval = time.Minute

const defaultConfig = `poll_interval: 3m
modes: [authored, assigned, review_requested, mentions, issues]
repos:
  allow: []
  deny: []
issues:
  labels: []
include_drafts: false
widget:
  anchor: top-right
  margin: 24
  width: 440
  height: 560
  idle_opacity: 0.45
  output: ""
`

type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	v, err := time.ParseDuration(strings.TrimSpace(value.Value))
	if err != nil {
		return fmt.Errorf("poll_interval: %w", err)
	}
	*d = Duration(v)
	return nil
}

type Repos struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

type Widget struct {
	Anchor      string  `yaml:"anchor"`
	Margin      int     `yaml:"margin"`
	Width       int     `yaml:"width"`
	Height      int     `yaml:"height"`
	IdleOpacity float64 `yaml:"idle_opacity"`
	Output      string  `yaml:"output"`
}

type IssueLabel struct {
	Repo  string `yaml:"repo"`
	Label string `yaml:"label"`
}

type Issues struct {
	Labels []IssueLabel `yaml:"labels"`
}

var anchors = []string{"top-left", "top-right", "bottom-left", "bottom-right"}

type Config struct {
	PollInterval  Duration `yaml:"poll_interval"`
	Modes         []string `yaml:"modes"`
	Repos         Repos    `yaml:"repos"`
	IncludeDrafts bool     `yaml:"include_drafts"`
	Issues        Issues   `yaml:"issues"`
	Widget        Widget   `yaml:"widget"`
}

func (c *Config) Interval() time.Duration {
	return max(time.Duration(c.PollInterval), minPollInterval)
}

func (c *Config) ModeEnabled(mode string) bool {
	for _, m := range c.Modes {
		if m == mode {
			return true
		}
	}
	return false
}

func (c *Config) RepoAllowed(repo string) bool {
	repo = strings.ToLower(repo)
	for _, p := range c.Repos.Deny {
		if match(p, repo) {
			return false
		}
	}
	if len(c.Repos.Allow) == 0 {
		return true
	}
	for _, p := range c.Repos.Allow {
		if match(p, repo) {
			return true
		}
	}
	return false
}

func match(pattern, repo string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" {
		return false
	}
	if !strings.Contains(pattern, "/") {
		pattern += "/*"
	}
	ok, err := path.Match(pattern, repo)
	return err == nil && ok
}

func (c *Config) validate() error {
	if len(c.Modes) == 0 {
		c.Modes = append([]string(nil), AllModes...)
	}
	for _, m := range c.Modes {
		known := false
		for _, a := range AllModes {
			if m == a {
				known = true
			}
		}
		if !known {
			return fmt.Errorf("unknown mode %q (valid: %s)", m, strings.Join(AllModes, ", "))
		}
	}
	for _, p := range append(append([]string(nil), c.Repos.Allow...), c.Repos.Deny...) {
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return fmt.Errorf("bad repo pattern %q: %w", p, err)
		}
	}
	for _, l := range c.Issues.Labels {
		if strings.Count(l.Repo, "/") != 1 || strings.TrimSpace(l.Label) == "" {
			return fmt.Errorf("issues.labels: need repo: owner/name and a label, got %q / %q", l.Repo, l.Label)
		}
	}
	if !slices.Contains(anchors, c.Widget.Anchor) {
		return fmt.Errorf("widget.anchor %q (valid: %s)", c.Widget.Anchor, strings.Join(anchors, ", "))
	}
	if c.Widget.IdleOpacity < 0.05 || c.Widget.IdleOpacity > 1 {
		return fmt.Errorf("widget.idle_opacity must be between 0.05 and 1")
	}
	if c.Widget.Width < 200 || c.Widget.Height < 120 {
		return fmt.Errorf("widget.width must be >= 200 and widget.height >= 120")
	}
	return nil
}

func Load(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(file, []byte(defaultConfig), 0o644); err != nil {
			return nil, err
		}
		data = []byte(defaultConfig)
	} else if err != nil {
		return nil, err
	}
	cfg := Defaults()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return cfg, nil
}

func Defaults() *Config {
	return &Config{
		PollInterval: Duration(3 * time.Minute),
		Modes:        append([]string(nil), AllModes...),
		Widget: Widget{
			Anchor:      "top-right",
			Margin:      24,
			Width:       440,
			Height:      560,
			IdleOpacity: 0.45,
		},
	}
}

func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "awac", "config.yaml"), nil
}

func StatePath() (string, error) {
	if runtime.GOOS == "darwin" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "awac", "state.json"), nil
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "awac", "state.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "awac", "state.json"), nil
}
