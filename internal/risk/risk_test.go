package risk

import (
	"strings"
	"testing"

	"github.com/DavidW475/ade/internal/git"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		glob, path string
		want       bool
	}{
		{"doc/**", "doc/a.md", true},
		{"doc/**", "doc/x/y/a.md", true},
		{"doc/**", "docs/a.md", false},
		{"*.md", "README.md", true},
		{"*.md", "doc/x/a.md", true},
		{"internal/api/auth*.go", "internal/api/auth.go", true},
		{"internal/api/auth*.go", "internal/api/x/auth.go", false},
		{"**/migrations/**", "internal/store/migrations/0001_a.sql", true},
		{"**/migrations/**", "migrations/0001_a.sql", true},
		{"internal/**/x.go", "internal/x.go", true},
		{"internal/**/x.go", "internal/a/b/x.go", true},
		{"/go.mod", "go.mod", true},
		{".github/workflows/**", ".github/workflows/ci.yml", true},
	} {
		if got := Match(c.glob, c.path); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.glob, c.path, got, c.want)
		}
	}
}

func diff(files ...git.FileChange) *git.Diff {
	d := &git.Diff{Files: files}
	for _, f := range files {
		d.Additions += f.Additions
		d.Deletions += f.Deletions
	}
	return d
}

func mod(p string, add, del int) git.FileChange {
	return git.FileChange{Path: p, Status: "modified", Additions: add, Deletions: del}
}

func rules(a Assessment) string {
	var r []string
	for _, x := range a.Reasons {
		if x.Points > 0 || x.Level != "" {
			r = append(r, x.Rule)
		}
	}
	return strings.Join(r, ",")
}

func TestAssessRules(t *testing.T) {
	cfg := &Config{Paths: Paths{
		Critical: []string{"internal/proxy/**"},
		High:     []string{"internal/store/**"},
		Low:      []string{"doc/**", "*.md"},
	}}
	for _, c := range []struct {
		name  string
		d     *git.Diff
		level string
		rules string
	}{
		{"empty", diff(), Low, ""},
		{"small fix", diff(mod("internal/x/a.go", 10, 2)), Low, ""},
		{"docs only, large", diff(mod("doc/guide.md", 900, 300), mod("README.md", 50, 0)), Low, ""},
		{"medium size", diff(mod("a.go", 400, 100), mod("b.go", 100, 0)), Medium, "size"},
		{"large", diff(mod("a.go", 900, 100), mod("b.go", 300, 0), mod("c.go", 10, 0), mod("d.go", 1, 0), mod("e.go", 1, 0)), High, "size,files"},
		{"dependencies", diff(mod("web/package.json", 1, 1), mod("go.sum", 3, 0)), Low, "dependencies"},
		{"dependencies and migration", diff(mod("go.mod", 1, 1), git.FileChange{Path: "internal/db/migrations/0013_x.sql", Status: "added", Additions: 10}), Medium, "dependencies,migrations"},
		{"deleted test", diff(git.FileChange{Path: "internal/x/a_test.go", Status: "deleted", Deletions: 40}, mod("internal/x/a.go", 10, 0)), Medium, "size,deleted_tests"},
		{"binary", diff(git.FileChange{Path: "logo.png", Status: "added", Binary: true}), Low, "binary"},
		{"high path", diff(mod("internal/store/runs.go", 2, 1)), High, "high_paths"},
		{"critical path", diff(mod("internal/proxy/proxy.go", 1, 0)), Critical, "critical_paths"},
		{"workflow", diff(mod(".github/workflows/ci.yml", 1, 0)), Critical, "critical_paths"},
		{"ade config", diff(mod(".ade/project.yaml", 1, 0)), Critical, "critical_paths"},
		{"renamed out of a critical path", diff(git.FileChange{Path: "x/proxy.go", OldPath: "internal/proxy/proxy.go", Status: "renamed"}), Critical, "critical_paths"},
		{"secret", diff(git.FileChange{Path: "config.go", Status: "modified", Additions: 1,
			Patch: "@@ -1 +1 @@\n-x\n+token := \"ghp_" + strings.Repeat("a", 36) + "\"\n"}), Critical, "secrets"},
		{"removed secret is fine", diff(git.FileChange{Path: "config.go", Status: "modified", Deletions: 1,
			Patch: "@@ -1 +1 @@\n-token := \"ghp_" + strings.Repeat("a", 36) + "\"\n"}), Low, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := Assess(c.d, cfg)
			if a.Level != c.level || rules(a) != c.rules {
				t.Errorf("Assess = %s (score %d, rules %q), want %s with %q; %+v", a.Level, a.Score, rules(a), c.level, c.rules, a.Reasons)
			}
		})
	}
}

func TestAssessThresholds(t *testing.T) {
	d := diff(mod("a.go", 300, 0)) // 15 points
	if a := Assess(d, nil); a.Level != Low || a.Score != 15 {
		t.Fatalf("default: %+v", a)
	}
	if a := Assess(d, &Config{Thresholds: Thresholds{Low: 10, Medium: 14}}); a.Level != High {
		t.Fatalf("strict thresholds: %+v", a)
	}
	if a := Assess(d, &Config{Thresholds: Thresholds{Low: 5}}); a.Level != Medium {
		t.Fatalf("only low set: %+v", a)
	}
}

func TestRaise(t *testing.T) {
	a := Assess(diff(mod("a.go", 1, 0)), nil)
	a.Raise(High, "review.json")
	if a.Level != High || a.Reasons[len(a.Reasons)-1].Rule != "agent" {
		t.Fatalf("raise: %+v", a)
	}
	a.Raise(Low, "assessment.json") // never lowers
	if a.Level != High {
		t.Fatalf("lowered: %+v", a)
	}
	a.Raise("bogus", "x")
	if a.Level != High || len(a.Reasons) != 3 {
		t.Fatalf("unknown level: %+v", a)
	}
}

func TestValidate(t *testing.T) {
	var none *Config
	if msg := none.Validate(); msg != "" {
		t.Fatal(msg)
	}
	ok := &Config{Paths: Paths{Critical: []string{"internal/**", "*.go"}}, Thresholds: Thresholds{Low: 10, Medium: 30}}
	if msg := ok.Validate(); msg != "" {
		t.Fatal(msg)
	}
	for _, c := range []*Config{
		{Paths: Paths{High: []string{""}}},
		{Paths: Paths{Low: []string{"doc/a**"}}},
		{Paths: Paths{Low: []string{"[x"}}},
		{Thresholds: Thresholds{Low: 30, Medium: 30}},
		{Thresholds: Thresholds{Low: -1}},
	} {
		if msg := c.Validate(); msg == "" {
			t.Errorf("%+v: no error", c)
		}
	}
}
