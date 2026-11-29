// Package project manages registered projects and their configuration (.ade/project.yaml).
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/DavidW475/ade/internal/approval"
	"github.com/DavidW475/ade/internal/git"
	"github.com/DavidW475/ade/internal/risk"
	"github.com/DavidW475/ade/internal/scm"
)

// ConfigFile is the path of the project configuration relative to the repository.
const ConfigFile = ".ade/project.yaml"

// KnownAdapters are the adapters allowed in project.yaml.
var KnownAdapters = []string{"claude", "codex", "pty"}

// Config is the contents of .ade/project.yaml. All fields are optional.
type Config struct {
	// Name is the display name; the default is the repository's directory name.
	Name string `yaml:"name" json:"name,omitempty"`
	// BaseBranch is the branch workspaces start from; the default is the branch determined
	// at registration.
	BaseBranch string `yaml:"base_branch" json:"base_branch,omitempty"`
	// Adapter is the default adapter for new agent sessions.
	Adapter string `yaml:"adapter" json:"adapter,omitempty"`
	// Setup are shell commands that run in a workspace after it was created.
	Setup []string `yaml:"setup" json:"setup,omitempty"`
	// Approvals defines which tools run without asking (sandbox/local).
	Approvals *approval.Config `yaml:"approvals" json:"approvals,omitempty"`
	// Budget limits the agents' costs (M8).
	Budget *Budget `yaml:"budget" json:"budget,omitempty"`
	// Triggers start factory runs automatically (M10).
	Triggers []Trigger `yaml:"triggers" json:"triggers,omitempty"`
	// SCM sets the provider if the remote URL doesn't reveal it (M13).
	SCM *scm.Override `yaml:"scm" json:"scm,omitempty"`
	// Risk tunes the risk assessment of changes (M14).
	Risk *risk.Config `yaml:"risk" json:"risk,omitempty"`
	// Checks are the project's quality commands (tests, lint, build) that gate: checks runs in
	// the workspace (#130).
	Checks []Check `yaml:"checks" json:"checks,omitempty"`
	// ChecksRequired: a factory with action: pull_request must have a gate: checks.
	ChecksRequired bool `yaml:"checks_required" json:"checks_required,omitempty"`
	// Delivery configures what happens after delivery (#128).
	Delivery *Delivery `yaml:"delivery" json:"delivery,omitempty"`
	// AutoMerge merges low-risk results of factory runs without a human (M14, #137).
	AutoMerge *AutoMerge `yaml:"auto_merge" json:"auto_merge,omitempty"`
}

// AutoMerge is the auto-merge policy of a project. The human approves the policy, not each
// change; every condition must hold, otherwise the run waits at its gate as usual.
type AutoMerge struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// MaxRisk is the highest risk level that is merged automatically: low or medium.
	MaxRisk string `yaml:"max_risk" json:"max_risk"`
	// Require are the conditions besides the risk.
	Require AutoMergeRequire `yaml:"require" json:"require"`
	// Strategy is merge, squash or rebase (default merge).
	Strategy string `yaml:"strategy" json:"strategy,omitempty"`
	// Factories restricts the policy to these factories (empty: all).
	Factories []string `yaml:"factories" json:"factories,omitempty"`
	// CITimeout is how long ADE waits for the PR's checks (default 1h).
	CITimeout time.Duration `yaml:"ci_timeout" json:"ci_timeout_ns,omitempty"`
}

// AutoMergeRequire are the conditions of the policy.
type AutoMergeRequire struct {
	// Checks: a gate: checks of the run passed for exactly these changes (default true).
	Checks *bool `yaml:"checks" json:"checks,omitempty"`
	// CI: the pull request's checks at the provider are green (default true).
	CI *bool `yaml:"ci" json:"ci,omitempty"`
	// Review is a factory condition that must be true, e.g. "review.verdict == 'approve'".
	Review string `yaml:"review" json:"review,omitempty"`
}

// DefaultCITimeout is how long auto-merge waits for the PR's checks.
const DefaultCITimeout = time.Hour

// NeedChecks reports whether a passed checks gate is required.
func (a *AutoMerge) NeedChecks() bool { return a.Require.Checks == nil || *a.Require.Checks }

// NeedCI reports whether green PR checks are required.
func (a *AutoMerge) NeedCI() bool { return a.Require.CI == nil || *a.Require.CI }

// CIWait returns the effective CI timeout.
func (a *AutoMerge) CIWait() time.Duration {
	if a.CITimeout <= 0 {
		return DefaultCITimeout
	}
	return a.CITimeout
}

// AutoMergeOn returns the policy if it is enabled (nil otherwise); c may be nil.
func (c *Config) AutoMergeOn() *AutoMerge {
	if c == nil || c.AutoMerge == nil || !c.AutoMerge.Enabled {
		return nil
	}
	return c.AutoMerge
}

// Delivery configures the follow-up of delivered workspaces.
type Delivery struct {
	// DiscardAfterMerge discards a workspace once its pull request is merged.
	DiscardAfterMerge bool `yaml:"discard_after_merge" json:"discard_after_merge,omitempty"`
}

// DiscardAfterMerge reports whether workspaces are discarded after the merge of their PR.
func (c *Config) DiscardAfterMerge() bool {
	return c != nil && c.Delivery != nil && c.Delivery.DiscardAfterMerge
}

// Check is a quality command of the project.
type Check struct {
	Name string `yaml:"name" json:"name"`
	Run  string `yaml:"run" json:"run"`
	// Timeout of the command (default DefaultCheckTimeout, at most MaxCheckTimeout).
	Timeout time.Duration `yaml:"timeout" json:"timeout_ns,omitempty"`
}

// Limits for checks.
const (
	DefaultCheckTimeout = 15 * time.Minute
	MaxCheckTimeout     = 2 * time.Hour
	maxChecks           = 20
)

// CheckTimeout returns the effective timeout.
func (c Check) CheckTimeout() time.Duration {
	if c.Timeout <= 0 {
		return DefaultCheckTimeout
	}
	return c.Timeout
}

// FindCheck returns the check with the name (nil: none); c may be nil.
func (c *Config) FindCheck(name string) *Check {
	if c == nil {
		return nil
	}
	for i := range c.Checks {
		if c.Checks[i].Name == name {
			return &c.Checks[i]
		}
	}
	return nil
}

// Budget are cost limits in USD; 0 means no limit.
type Budget struct {
	// SessionUSD applies per session (can be overridden at start).
	SessionUSD float64 `yaml:"session_usd" json:"session_usd,omitempty"`
	// MonthlyUSD applies to all sessions of the project in the calendar month (UTC).
	MonthlyUSD float64 `yaml:"monthly_usd" json:"monthly_usd,omitempty"`
}

// MaxBudgetUSD is the largest allowed budget value.
const MaxBudgetUSD = 1e6

// SessionBudget returns the session budget (0: none); c may be nil.
func (c *Config) SessionBudget() float64 {
	if c == nil || c.Budget == nil {
		return 0
	}
	return c.Budget.SessionUSD
}

// MonthlyBudget returns the monthly budget (0: none); c may be nil.
func (c *Config) MonthlyBudget() float64 {
	if c == nil || c.Budget == nil {
		return 0
	}
	return c.Budget.MonthlyUSD
}

// ConfigError is an invalid project.yaml.
type ConfigError struct {
	Path string
	Msg  string
}

func (e *ConfigError) Error() string { return fmt.Sprintf("%s: %s", e.Path, e.Msg) }

// LoadConfig reads .ade/project.yaml from repo. If the file is missing, the result is an
// empty configuration without an error. Invalid files return a *ConfigError.
func LoadConfig(ctx context.Context, repo string) (*Config, error) {
	path := filepath.Join(repo, ConfigFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return &Config{}, &ConfigError{Path: ConfigFile, Msg: err.Error()}
	}
	return ParseConfig(ctx, data)
}

// ParseConfig checks and reads the contents of a project.yaml.
func ParseConfig(ctx context.Context, data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return &Config{}, &ConfigError{Path: ConfigFile, Msg: strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	if msg := cfg.validate(ctx); msg != "" {
		return &Config{}, &ConfigError{Path: ConfigFile, Msg: msg}
	}
	return &cfg, nil
}

func (c *Config) validate(ctx context.Context) string {
	c.Name = strings.TrimSpace(c.Name)
	if len(c.Name) > 100 {
		return "name: at most 100 characters"
	}
	if c.BaseBranch != "" && !git.ValidBranchName(ctx, c.BaseBranch) {
		return fmt.Sprintf("base_branch: %q is not a valid branch name", c.BaseBranch)
	}
	if c.Adapter != "" && !slices.Contains(KnownAdapters, c.Adapter) {
		return fmt.Sprintf("adapter: %q is unknown (allowed: %s)", c.Adapter, strings.Join(KnownAdapters, ", "))
	}
	for i, cmd := range c.Setup {
		if strings.TrimSpace(cmd) == "" {
			return fmt.Sprintf("setup[%d]: empty command", i)
		}
	}
	if err := c.Approvals.Validate(); err != nil {
		return err.Error()
	}
	if msg := validateTriggers(c.Triggers); msg != "" {
		return msg
	}
	if msg := c.SCM.Validate(); msg != "" {
		return msg
	}
	if msg := c.Risk.Validate(); msg != "" {
		return msg
	}
	if a := c.AutoMerge; a != nil {
		switch a.MaxRisk {
		case risk.Low, risk.Medium:
		case "":
			if a.Enabled {
				return "auto_merge.max_risk: missing (low or medium)"
			}
		default:
			return fmt.Sprintf("auto_merge.max_risk: %q is invalid (low or medium – high and critical are never merged automatically)", a.MaxRisk)
		}
		switch a.Strategy {
		case "", "merge", "squash", "rebase":
		default:
			return fmt.Sprintf("auto_merge.strategy: %q is invalid (merge, squash, rebase)", a.Strategy)
		}
		for _, f := range a.Factories {
			if !triggerNameRE.MatchString(f) {
				return fmt.Sprintf("auto_merge.factories: %q is not a valid factory name", f)
			}
		}
		if a.CITimeout < 0 || a.CITimeout > 24*time.Hour {
			return "auto_merge.ci_timeout: at most 24h"
		}
		if len(a.Require.Review) > 500 {
			return "auto_merge.require.review: at most 500 characters"
		}
	}
	if len(c.Checks) > maxChecks {
		return fmt.Sprintf("checks: at most %d", maxChecks)
	}
	for i, ch := range c.Checks {
		if !triggerNameRE.MatchString(ch.Name) {
			return fmt.Sprintf("checks[%d].name: %q is invalid (lowercase letters, digits, - and _)", i, ch.Name)
		}
		if c.FindCheck(ch.Name) != &c.Checks[i] {
			return fmt.Sprintf("checks[%d].name: %s already exists", i, ch.Name)
		}
		if strings.TrimSpace(ch.Run) == "" || len(ch.Run) > 4096 {
			return fmt.Sprintf("checks.%s.run: 1 to 4096 characters", ch.Name)
		}
		if ch.Timeout < 0 || ch.Timeout > MaxCheckTimeout {
			return fmt.Sprintf("checks.%s.timeout: at most %s", ch.Name, MaxCheckTimeout)
		}
	}
	if b := c.Budget; b != nil {
		for _, v := range []struct {
			name string
			v    float64
		}{{"budget.session_usd", b.SessionUSD}, {"budget.monthly_usd", b.MonthlyUSD}} {
			if v.v < 0 || v.v > MaxBudgetUSD || v.v != v.v {
				return fmt.Sprintf("%s: between 0 and %.0f", v.name, MaxBudgetUSD)
			}
		}
	}
	return ""
}
