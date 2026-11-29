// Package risk assesses how risky a change is, deterministically from the diff and the
// project's path classes (ADR-030). An agent's opinion can raise the level, never lower it.
package risk

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/DavidW475/ade/internal/git"
)

// Levels from low to critical.
const (
	Low      = "low"
	Medium   = "medium"
	High     = "high"
	Critical = "critical"
)

// Levels are all levels in ascending order.
var Levels = []string{Low, Medium, High, Critical}

// Rank returns the position of a level (-1: unknown).
func Rank(level string) int { return slices.Index(Levels, level) }

// Default thresholds: score up to Low is low, up to Medium medium, above high.
const (
	DefaultLowThreshold    = 20
	DefaultMediumThreshold = 50
)

// Config is the `risk` block in .ade/project.yaml.
type Config struct {
	Paths      Paths      `yaml:"paths" json:"paths"`
	Thresholds Thresholds `yaml:"thresholds" json:"thresholds"`
}

// Paths are path classes as globs relative to the repository (`**` matches any number of
// directories, `*` within one directory).
type Paths struct {
	// Critical: a change here is always level critical.
	Critical []string `yaml:"critical" json:"critical,omitempty"`
	// High: a change here is at least level high.
	High []string `yaml:"high" json:"high,omitempty"`
	// Low: files only here (e.g. docs) add no size points.
	Low []string `yaml:"low" json:"low,omitempty"`
}

// Thresholds map the score to a level.
type Thresholds struct {
	Low    int `yaml:"low" json:"low,omitempty"`
	Medium int `yaml:"medium" json:"medium,omitempty"`
}

// Validate checks the block and returns an error text (empty: valid).
func (c *Config) Validate() string {
	if c == nil {
		return ""
	}
	for name, globs := range map[string][]string{"critical": c.Paths.Critical, "high": c.Paths.High, "low": c.Paths.Low} {
		if len(globs) > 100 {
			return fmt.Sprintf("risk.paths.%s: at most 100 patterns", name)
		}
		for _, g := range globs {
			if err := validGlob(g); err != nil {
				return fmt.Sprintf("risk.paths.%s: %q: %v", name, g, err)
			}
		}
	}
	t := c.Thresholds
	if t.Low < 0 || t.Medium < 0 || t.Low > 1000 || t.Medium > 1000 {
		return "risk.thresholds: between 0 and 1000"
	}
	if t.Low != 0 && t.Medium != 0 && t.Low >= t.Medium {
		return "risk.thresholds: low must be smaller than medium"
	}
	return ""
}

func (c *Config) thresholds() (low, medium int) {
	low, medium = DefaultLowThreshold, DefaultMediumThreshold
	if c != nil && c.Thresholds.Low > 0 {
		low = c.Thresholds.Low
	}
	if c != nil && c.Thresholds.Medium > 0 {
		medium = c.Thresholds.Medium
	}
	if medium <= low {
		medium = low + 1
	}
	return low, medium
}

// Reason is one rule's contribution.
type Reason struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
	Points int    `json:"points"`
	// Level is set if the rule sets a minimum level (critical paths, secrets, agent).
	Level string `json:"level,omitempty"`
}

// Assessment is the result (artifact risk.json).
type Assessment struct {
	Level   string   `json:"level"`
	Score   int      `json:"score"`
	Reasons []Reason `json:"reasons"`
}

// Raise sets the level to at least level (from an agent's assessment) and records why.
func (a *Assessment) Raise(level, source string) {
	if Rank(level) < 0 {
		return
	}
	a.Reasons = append(a.Reasons, Reason{Rule: "agent", Detail: fmt.Sprintf("%s rates the risk %s", source, level), Level: level})
	if Rank(level) > Rank(a.Level) {
		a.Level = level
	}
}

// Built-in rules. Points are deliberately coarse; the project tunes them with path classes and
// thresholds.
var (
	// sensitivePaths affect CI secrets or ADE itself: always critical (like the highlighting in
	// the review and the gate for pull requests without review, #103).
	sensitivePaths = []string{".github/workflows/**", ".github/actions/**", ".ade/**", ".gitlab-ci.yml",
		"azure-pipelines.yml", "azure-pipelines.yaml", "**/azure-pipelines*.yml", "**/azure-pipelines*.yaml", "Jenkinsfile"}
	dependencyFiles = []string{"go.mod", "go.sum", "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock",
		"requirements*.txt", "pyproject.toml", "poetry.lock", "Pipfile", "Pipfile.lock", "Cargo.toml", "Cargo.lock",
		"Gemfile", "Gemfile.lock", "pom.xml", "build.gradle", "build.gradle.kts", "*.csproj", "packages.config", "composer.json", "composer.lock"}
	migrationPaths = []string{"**/migrations/**", "**/migration/**", "**/migrate/**", "**/*.sql"}
	testFiles      = []string{"**/*_test.go", "**/*.test.*", "**/*.spec.*", "**/test/**", "**/tests/**", "**/__tests__/**", "**/test_*.py"}
	secretRE       = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{50,}|sk-(?:ant-)?[A-Za-z0-9_-]{32,}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35}`)
)

const (
	pointsPerLines    = 20 // one point per 20 changed lines …
	maxSizePoints     = 60 // … up to 60 (about 1200 lines alone are high)
	freeFiles         = 3  // files beyond these add a point each …
	maxFilePoints     = 15 // … up to 15
	pointsDependency  = 15
	pointsMigration   = 20
	pointsDeletedTest = 25
	pointsBinary      = 10
	pointsHigh        = 25
)

// Assess evaluates a diff. With a patch (git.Diff with withPatch) added lines are also searched
// for secrets.
func Assess(d *git.Diff, c *Config) Assessment {
	a := Assessment{Level: Low, Reasons: []Reason{}}
	if d == nil || len(d.Files) == 0 {
		return a
	}
	var critical, high, deps, migrations, deletedTests, binaries, secrets []string
	var lines, files int
	for _, f := range d.Files {
		paths := []string{f.Path}
		if f.OldPath != "" && f.OldPath != f.Path {
			paths = append(paths, f.OldPath)
		}
		isLow := c != nil && len(c.Paths.Low) > 0
		for _, p := range paths {
			switch {
			case matchAny(sensitivePaths, p) || (c != nil && matchAny(c.Paths.Critical, p)):
				critical = appendOnce(critical, p)
			case c != nil && matchAny(c.Paths.High, p):
				high = appendOnce(high, p)
			}
			if c == nil || !matchAny(c.Paths.Low, p) {
				isLow = false
			}
			if matchAny(dependencyFiles, p) || matchAny(dependencyFiles, path.Base(p)) {
				deps = appendOnce(deps, p)
			}
			if matchAny(migrationPaths, p) {
				migrations = appendOnce(migrations, p)
			}
		}
		if f.Status == "deleted" && matchAny(testFiles, f.Path) {
			deletedTests = append(deletedTests, f.Path)
		}
		if f.Binary {
			binaries = append(binaries, f.Path)
		}
		if f.Patch != "" && hasSecret(f.Patch) {
			secrets = append(secrets, f.Path)
		}
		if !isLow {
			lines += f.Additions + f.Deletions
			files++
		}
	}

	add := func(r Reason) {
		a.Score += r.Points
		a.Reasons = append(a.Reasons, r)
	}
	size := min(lines/pointsPerLines, maxSizePoints)
	add(Reason{Rule: "size", Detail: fmt.Sprintf("%d changed lines in %d files (outside low-risk paths)", lines, files), Points: size})
	if files > freeFiles {
		add(Reason{Rule: "files", Detail: fmt.Sprintf("%d files", files), Points: min(files-freeFiles, maxFilePoints)})
	}
	if len(deps) > 0 {
		add(Reason{Rule: "dependencies", Detail: list(deps), Points: pointsDependency})
	}
	if len(migrations) > 0 {
		add(Reason{Rule: "migrations", Detail: list(migrations), Points: pointsMigration})
	}
	if len(deletedTests) > 0 {
		add(Reason{Rule: "deleted_tests", Detail: list(deletedTests), Points: pointsDeletedTest})
	}
	if len(binaries) > 0 {
		add(Reason{Rule: "binary", Detail: list(binaries), Points: pointsBinary})
	}
	minLevel := Low
	if len(high) > 0 {
		add(Reason{Rule: "high_paths", Detail: list(high), Points: pointsHigh, Level: High})
		minLevel = High
	}
	if len(secrets) > 0 {
		add(Reason{Rule: "secrets", Detail: "possible secret added in " + list(secrets), Level: Critical})
		minLevel = Critical
	}
	if len(critical) > 0 {
		add(Reason{Rule: "critical_paths", Detail: list(critical), Level: Critical})
		minLevel = Critical
	}

	low, medium := c.thresholds()
	switch {
	case a.Score <= low:
		a.Level = Low
	case a.Score <= medium:
		a.Level = Medium
	default:
		a.Level = High
	}
	if Rank(minLevel) > Rank(a.Level) {
		a.Level = minLevel
	}
	return a
}

// hasSecret searches the added lines of a patch.
func hasSecret(patch string) bool {
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && secretRE.MatchString(line) {
			return true
		}
	}
	return false
}

func appendOnce(l []string, s string) []string {
	if slices.Contains(l, s) {
		return l
	}
	return append(l, s)
}

// list joins paths for a reason, at most five.
func list(ps []string) string {
	if len(ps) <= 5 {
		return strings.Join(ps, ", ")
	}
	return strings.Join(ps[:5], ", ") + fmt.Sprintf(" and %d more", len(ps)-5)
}

func matchAny(globs []string, p string) bool {
	for _, g := range globs {
		if Match(g, p) {
			return true
		}
	}
	return false
}

// Match reports whether the path matches the glob. `**` as a whole segment matches any number
// of segments (also none); other segments follow path.Match. A glob without "/" matches the file
// name in every directory (like .gitignore).
func Match(glob, p string) bool {
	glob = strings.TrimPrefix(glob, "/")
	if !strings.Contains(glob, "/") {
		ok, _ := path.Match(glob, path.Base(p))
		return ok
	}
	return matchSegments(strings.Split(glob, "/"), strings.Split(p, "/"))
}

func matchSegments(g, p []string) bool {
	for len(g) > 0 {
		if g[0] == "**" {
			if len(g) == 1 {
				return true
			}
			for i := 0; i <= len(p); i++ {
				if matchSegments(g[1:], p[i:]) {
					return true
				}
			}
			return false
		}
		if len(p) == 0 {
			return false
		}
		if ok, _ := path.Match(g[0], p[0]); !ok {
			return false
		}
		g, p = g[1:], p[1:]
	}
	return len(p) == 0
}

func validGlob(g string) error {
	if g == "" || len(g) > 256 {
		return fmt.Errorf("1 to 256 characters")
	}
	for _, seg := range strings.Split(strings.TrimPrefix(g, "/"), "/") {
		if seg == "**" {
			continue
		}
		if strings.Contains(seg, "**") {
			return fmt.Errorf("** must be a whole path segment")
		}
		if _, err := path.Match(seg, ""); err != nil {
			return err
		}
	}
	return nil
}
