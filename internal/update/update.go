// Package update checks GitHub for new ADE releases and replaces the running binary with a
// verified release (#125, ADR-040).
//
// The check asks the GitHub API for the latest release (no credentials, no user data). An
// update downloads the release archive and checksums.txt of exactly that release, verifies the
// SHA-256 (and the build provenance with `gh attestation verify` if gh is logged in), checks
// that the new binary runs and reports the expected version, and only then replaces the binary
// atomically with rename. The old binary stays as <binary>.previous for a rollback.
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/DavidW475/ade/internal/apperr"
)

const (
	// Repo is the GitHub repository of the releases.
	Repo = "DavidW475/ade"
	// DefaultAPI is the GitHub API.
	DefaultAPI = "https://api.github.com"
	// CheckInterval is how often the daemon looks for new releases.
	CheckInterval = 6 * time.Hour
	// PreviousSuffix is appended to the binary's name for the kept old version.
	PreviousSuffix = ".previous"

	// maxBinary limits the unpacked binary and the downloaded archive.
	maxBinary = 512 << 20
	// maxChecksums limits checksums.txt and the API's answer.
	maxMeta = 4 << 20
)

// States of an update.
const (
	StateIdle       = "idle"
	StateRunning    = "running"
	StateRestarting = "restarting"
	StateFailed     = "failed"
)

// Release is a release on GitHub.
type Release struct {
	Version  Version
	Tag      string
	NotesURL string
	// Assets maps the asset name to its download URL.
	Assets map[string]string
}

// Options configures an Updater.
type Options struct {
	// Current is the running version (main.version).
	Current string
	// Check false disables every request to GitHub (update.check: false).
	Check bool
	// Prereleases also offers release candidates (update.prereleases).
	Prereleases bool
	// API is the base URL of the GitHub API (default DefaultAPI) and Repo the repository
	// (default Repo); both replaceable for tests.
	API  string
	Repo string
	// Client makes the requests (default: 10 minute timeout).
	Client *http.Client
	// Executable returns the path of the binary to replace (default: os.Executable with
	// symlinks resolved).
	Executable func() (string, error)
	// Arch is the architecture of the asset (default runtime.GOARCH).
	Arch string
	// GH is the gh binary for the attestation check ("" = look it up in PATH, "-" = never).
	GH     string
	Logger *slog.Logger

	// allowHTTP allows http:// download URLs (tests with httptest).
	allowHTTP bool
}

// Status is the state of the check and of a running update (GET /api/update).
type Status struct {
	Current string `json:"current"`
	// Latest is the newest release found (empty: not checked yet or nothing found).
	Latest   string `json:"latest,omitempty"`
	NotesURL string `json:"notes_url,omitempty"`
	// Available: Latest is newer than Current.
	Available bool `json:"available"`
	// CanUpdate: an update can be started now; otherwise Reason says why not.
	CanUpdate bool       `json:"can_update"`
	Reason    string     `json:"reason,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// CheckError is the error of the last check.
	CheckError string `json:"check_error,omitempty"`
	// State is idle, running, restarting or failed; Phase what a running update does.
	State string `json:"state"`
	Phase string `json:"phase,omitempty"`
	// Target is the version a running (or the last) update installs.
	Target string `json:"target,omitempty"`
	Error  string `json:"error,omitempty"`
	// Note is a remark of the last update, e.g. that only the checksum was verified.
	Note string `json:"note,omitempty"`
}

// Result describes an installed update.
type Result struct {
	From, To string
	Binary   string
	Previous string
	// Attested: gh verified the build provenance; otherwise Note says why not.
	Attested bool
	Note     string
}

// Updater checks for releases and installs them. It is safe for concurrent use.
type Updater struct {
	opts    Options
	current Version
	dev     bool

	mu        sync.Mutex
	latest    *Release
	etag      string
	checkedAt time.Time
	checkErr  error
	state     string
	phase     string
	target    string
	lastErr   string
	note      string
}

// New creates an Updater.
func New(opts Options) *Updater {
	if opts.API == "" {
		opts.API = DefaultAPI
	}
	opts.API = strings.TrimSuffix(opts.API, "/")
	if opts.Repo == "" {
		opts.Repo = Repo
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 10 * time.Minute}
	}
	if opts.Executable == nil {
		opts.Executable = Executable
	}
	if opts.Arch == "" {
		opts.Arch = runtime.GOARCH
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	u := &Updater{opts: opts, state: StateIdle}
	u.current, u.dev = ParseVersion(opts.Current)
	u.dev = !u.dev
	return u
}

// Executable returns the running binary with symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// AssetName is the release archive for an architecture.
func AssetName(arch string) string { return "ade_linux_" + arch + ".tar.gz" }

// Dev reports whether the running binary is a development build (never updates itself).
func (u *Updater) Dev() bool { return u.dev }

// CheckEnabled reports whether the updater may ask GitHub.
func (u *Updater) CheckEnabled() bool { return u.opts.Check && !u.dev }

// Run checks at the start and then every interval until ctx is done.
func (u *Updater) Run(ctx context.Context, interval time.Duration) {
	if !u.CheckEnabled() {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := u.Check(ctx); err != nil && ctx.Err() == nil {
			u.opts.Logger.Info("update check failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check asks GitHub for the latest release. Without update.check and for development builds it
// does nothing.
func (u *Updater) Check(ctx context.Context) error {
	if !u.CheckEnabled() {
		return nil
	}
	rel, err := u.fetchLatest(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.checkedAt, u.checkErr = time.Now().UTC(), err
	if err == nil && rel != nil {
		u.latest = rel
		if u.current.Less(rel.Version) {
			u.opts.Logger.Info("new ADE release available", "current", u.opts.Current, "latest", rel.Tag)
		}
	}
	return err
}

// ghRelease is the part of a release in the GitHub API.
type ghRelease struct {
	TagName    string `json:"tag_name"`
	HTMLURL    string `json:"html_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// fetchLatest returns the newest release (nil, nil: unchanged since the last check, 304).
func (u *Updater) fetchLatest(ctx context.Context) (*Release, error) {
	p := "/repos/" + u.opts.Repo + "/releases/latest"
	if u.opts.Prereleases {
		p = "/repos/" + u.opts.Repo + "/releases?per_page=30"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.opts.API+p, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ade-update-check")
	u.mu.Lock()
	if u.etag != "" {
		req.Header.Set("If-None-Match", u.etag)
	}
	u.mu.Unlock()
	resp, err := u.opts.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask GitHub for releases: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("no release published yet")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("GitHub answers %s", resp.Status)
	}
	var list []ghRelease
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxMeta))
	if u.opts.Prereleases {
		err = dec.Decode(&list)
	} else {
		var one ghRelease
		err = dec.Decode(&one)
		list = []ghRelease{one}
	}
	if err != nil {
		return nil, fmt.Errorf("read GitHub's answer: %w", err)
	}
	var best *Release
	for _, r := range list {
		v, ok := ParseVersion(r.TagName)
		if !ok || r.Draft || (v.Prerelease() && !u.opts.Prereleases) {
			continue
		}
		if best != nil && !best.Version.Less(v) {
			continue
		}
		best = &Release{Version: v, Tag: r.TagName, NotesURL: r.HTMLURL, Assets: map[string]string{}}
		for _, a := range r.Assets {
			best.Assets[a.Name] = a.URL
		}
	}
	if best == nil {
		return nil, errors.New("no matching release found")
	}
	u.mu.Lock()
	u.etag = resp.Header.Get("ETag")
	u.mu.Unlock()
	return best, nil
}

// Status returns the state of the check and of the update.
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := Status{
		Current: u.opts.Current, State: u.state, Phase: u.phase, Target: u.target,
		Error: u.lastErr, Note: u.note,
	}
	if !u.checkedAt.IsZero() {
		t := u.checkedAt
		s.CheckedAt = &t
	}
	if u.checkErr != nil {
		s.CheckError = u.checkErr.Error()
	}
	if u.latest != nil {
		s.Latest, s.NotesURL = u.latest.Tag, u.latest.NotesURL
		s.Available = !u.dev && u.current.Less(u.latest.Version)
	}
	s.Reason = u.reasonLocked()
	s.CanUpdate = s.Available && s.Reason == ""
	return s
}

// reasonLocked returns why no update can be started ("" = possible if one is available).
func (u *Updater) reasonLocked() string {
	switch {
	case u.dev:
		return "built from source – development builds don't update themselves"
	case !u.opts.Check:
		return "the update check is disabled (update.check: false)"
	case u.state == StateRunning || u.state == StateRestarting:
		return "an update is already running"
	}
	if err := u.writable(); err != nil {
		return err.Error()
	}
	return ""
}

// writable checks that the binary's directory accepts the new binary.
func (u *Updater) writable() error {
	exe, err := u.opts.Executable()
	if err != nil {
		return fmt.Errorf("binary not found: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(exe), ".ade-update-check-*")
	if err != nil {
		return fmt.Errorf("binary not writable: %s", filepath.Dir(exe))
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	return nil
}

// Start installs the latest release in the background; installed is called after the binary
// was replaced (the daemon restarts there). It fails with Conflict while an update runs and with
// Invalid if no update is possible.
func (u *Updater) Start(installed func(Result)) error {
	u.mu.Lock()
	if u.state == StateRunning || u.state == StateRestarting {
		u.mu.Unlock()
		return apperr.Conflict("an update is already running")
	}
	if r := u.reasonLocked(); r != "" {
		u.mu.Unlock()
		return apperr.Invalid("%s", r)
	}
	rel := u.latest
	if rel == nil || !u.current.Less(rel.Version) {
		u.mu.Unlock()
		return apperr.Invalid("no newer release available")
	}
	u.state, u.phase, u.target, u.lastErr, u.note = StateRunning, "starting", rel.Tag, "", ""
	u.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		res, err := u.Apply(ctx, rel, u.setPhase)
		u.mu.Lock()
		if err != nil {
			u.state, u.phase, u.lastErr = StateFailed, "", err.Error()
			u.mu.Unlock()
			u.opts.Logger.Warn("update failed", "to", rel.Tag, "err", err)
			return
		}
		u.state, u.phase, u.note = StateRestarting, "restarting", res.Note
		u.mu.Unlock()
		u.opts.Logger.Info("update installed", "from", res.From, "to", res.To, "binary", res.Binary, "attested", res.Attested)
		if installed != nil {
			installed(*res)
		}
	}()
	return nil
}

// Fail marks the update as failed after the binary was replaced (e.g. the restart failed).
func (u *Updater) Fail(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.state, u.phase, u.lastErr = StateFailed, "", err.Error()
}

func (u *Updater) setPhase(p string) {
	u.mu.Lock()
	u.phase = p
	u.mu.Unlock()
}

// Latest returns the newest release found by the last check (nil: none).
func (u *Updater) Latest() *Release {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.latest
}

// Apply downloads, verifies and installs a release synchronously. progress (optional) gets
// the phases. On any error the binary stays unchanged.
func (u *Updater) Apply(ctx context.Context, rel *Release, progress func(string)) (*Result, error) {
	if progress == nil {
		progress = func(string) {}
	}
	if u.dev {
		return nil, apperr.Invalid("built from source – development builds don't update themselves")
	}
	exe, err := u.opts.Executable()
	if err != nil {
		return nil, fmt.Errorf("binary not found: %w", err)
	}
	dir := filepath.Dir(exe)
	if err := u.writable(); err != nil {
		return nil, err
	}
	asset := AssetName(u.opts.Arch)
	archiveURL, sumsURL := rel.Assets[asset], rel.Assets["checksums.txt"]
	switch {
	case archiveURL == "":
		return nil, fmt.Errorf("release %s has no %s (architecture %s)", rel.Tag, asset, u.opts.Arch)
	case sumsURL == "":
		return nil, fmt.Errorf("release %s has no checksums.txt", rel.Tag)
	}

	progress("downloading")
	sums, err := u.download(ctx, sumsURL, maxMeta)
	if err != nil {
		return nil, fmt.Errorf("download checksums.txt: %w", err)
	}
	want, err := checksumFor(sums, asset)
	if err != nil {
		return nil, err
	}
	archive, err := os.CreateTemp(dir, ".ade-update-*.tar.gz")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(archive.Name()) }()
	got, err := u.downloadTo(ctx, archiveURL, archive)
	if cerr := archive.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", asset, err)
	}

	progress("verifying")
	if got != want {
		return nil, fmt.Errorf("checksum of %s does not match checksums.txt (got %s, want %s) – download discarded", asset, got, want)
	}
	res := &Result{From: u.opts.Current, To: rel.Tag, Binary: exe, Previous: exe + PreviousSuffix}
	res.Attested, res.Note, err = u.attest(ctx, archive.Name())
	if err != nil {
		return nil, err
	}

	progress("installing")
	bin, err := extractBinary(archive.Name(), dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(bin) }()
	if err := checkRuns(ctx, bin, rel.Tag); err != nil {
		return nil, err
	}
	if err := keepPrevious(exe, res.Previous); err != nil {
		return nil, fmt.Errorf("keep the old binary as %s: %w", res.Previous, err)
	}
	if err := os.Rename(bin, exe); err != nil {
		return nil, fmt.Errorf("replace %s: %w", exe, err)
	}
	return res, nil
}

func (u *Updater) checkURL(raw string) error {
	p, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if p.Scheme != "https" && (!u.opts.allowHTTP || p.Scheme != "http") {
		return fmt.Errorf("refusing to download over %s: %s", p.Scheme, raw)
	}
	return nil
}

func (u *Updater) get(ctx context.Context, raw string) (*http.Response, error) {
	if err := u.checkURL(raw); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ade-update")
	resp, err := u.opts.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("server answers %s", resp.Status)
	}
	return resp, nil
}

func (u *Updater) download(ctx context.Context, raw string, limit int64) ([]byte, error) {
	resp, err := u.get(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("file too large")
	}
	return data, nil
}

// downloadTo writes the download to w and returns its SHA-256 (hex).
func (u *Updater) downloadTo(ctx context.Context, raw string, w io.Writer) (string, error) {
	resp, err := u.get(ctx, raw)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, maxBinary+1))
	if err != nil {
		return "", err
	}
	if n > maxBinary {
		return "", errors.New("file too large")
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		return "", fmt.Errorf("incomplete download (%d of %d bytes)", n, resp.ContentLength)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checksumFor finds the SHA-256 of name in a checksums.txt ("<hex>  <name>" per line).
func checksumFor(sums []byte, name string) (string, error) {
	for line := range strings.SplitSeq(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			sum := strings.ToLower(f[0])
			if b, err := hex.DecodeString(sum); err != nil || len(b) != sha256.Size {
				return "", fmt.Errorf("checksums.txt: invalid SHA-256 for %s", name)
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("checksums.txt has no entry for %s", name)
}

// attest verifies the build provenance with gh if it is installed and logged in. A failed
// verification is an error; without gh only the checksum counts (note says so).
func (u *Updater) attest(ctx context.Context, archive string) (bool, string, error) {
	const skipped = "only the checksum was verified"
	gh := u.opts.GH
	if gh == "-" {
		return false, skipped + " (attestation check disabled)", nil
	}
	if gh == "" {
		p, err := exec.LookPath("gh")
		if err != nil {
			return false, skipped + " (gh not installed)", nil
		}
		gh = p
	}
	actx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// gh before 2.49 has no attestation command.
	if err := exec.CommandContext(actx, gh, "attestation", "verify", "--help").Run(); err != nil { //nolint:gosec // G204: gh from PATH or the options
		return false, skipped + " (gh is too old for `gh attestation`, 2.49 or newer needed)", nil
	}
	if err := exec.CommandContext(actx, gh, "auth", "status").Run(); err != nil { //nolint:gosec // G204: see above
		return false, skipped + " (gh not logged in)", nil
	}
	out, err := exec.CommandContext(actx, gh, "attestation", "verify", archive, "--repo", u.opts.Repo).CombinedOutput() //nolint:gosec // G204: see above
	if err != nil {
		return false, "", fmt.Errorf("gh attestation verify failed – download discarded: %s", lastLine(string(out), err))
	}
	return true, "", nil
}

func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
		return l
	}
	return err.Error()
}

// extractBinary unpacks the file "ade" from the archive into a temp file in dir (mode 0755).
func extractBinary(archive, dir string) (string, error) {
	f, err := os.Open(archive) //nolint:gosec // G304: our own temp file
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("unpack the archive: %w", err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return "", errors.New("the archive contains no ade binary")
		}
		if err != nil {
			return "", fmt.Errorf("unpack the archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg || filepath.Clean(h.Name) != "ade" {
			continue
		}
		out, err := os.CreateTemp(dir, ".ade-new-*")
		if err != nil {
			return "", err
		}
		n, err := io.Copy(out, io.LimitReader(tr, maxBinary+1))
		if err == nil && n > maxBinary {
			err = errors.New("binary too large")
		}
		if err == nil {
			err = out.Chmod(0o755) //nolint:gosec // G302: an executable
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(out.Name())
			return "", fmt.Errorf("unpack the binary: %w", err)
		}
		return out.Name(), nil
	}
}

// checkRuns starts `<bin> version` and expects the version of the release.
func checkRuns(ctx context.Context, bin, tag string) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "version").Output() //nolint:gosec // G204: the verified new binary
	if err != nil {
		return fmt.Errorf("the new binary does not run (%w) – binary unchanged", err)
	}
	if !strings.HasPrefix(string(out), "ade "+tag+" ") {
		return fmt.Errorf("the new binary reports %q instead of %s – binary unchanged", strings.TrimSpace(string(out)), tag)
	}
	return nil
}

// keepPrevious keeps the current binary as previous: a hard link, otherwise a copy.
func keepPrevious(exe, previous string) error {
	tmp := previous + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Link(exe, tmp); err != nil {
		if err := copyFile(exe, tmp); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return os.Rename(tmp, previous)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // G304: the own binary
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755) //nolint:gosec // G302,G304: an executable next to the own binary
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Rollback swaps the binary with <binary>.previous; running it twice undoes the rollback.
func Rollback(exe string) (previous string, err error) {
	previous = exe + PreviousSuffix
	if _, err := os.Stat(previous); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return previous, fmt.Errorf("no previous version found (%s)", previous)
		}
		return previous, err
	}
	tmp := exe + ".rollback"
	_ = os.Remove(tmp)
	if err := os.Link(exe, tmp); err != nil {
		if err := copyFile(exe, tmp); err != nil {
			_ = os.Remove(tmp)
			return previous, err
		}
	}
	if err := os.Rename(previous, exe); err != nil {
		_ = os.Remove(tmp)
		return previous, err
	}
	return previous, os.Rename(tmp, previous)
}
