package update

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Where releases live.
const (
	Repo        = "ahmadyazdanii/squad-voice"
	APIURL      = "https://api.github.com/repos/" + Repo + "/releases/latest"
	ReleasesURL = "https://github.com/" + Repo + "/releases"
	downloadURL = "https://github.com/" + Repo + "/releases/download"
)

var tagRE = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

// Schedule.
const (
	FirstCheckDelay = 30 * time.Second
	CheckInterval   = 6 * time.Hour
	checkJitter     = 30 * time.Minute
	backoffStart    = 10 * time.Minute
	// RoomDownloadRate limits the download while in a room so it never hurts voice.
	RoomDownloadRate = 2 << 20
)

// State of the updater.
type State int

// States.
const (
	StateIdle        State = iota // nothing to report (or up to date)
	StateDisabled                 // no key, development build, or not allowed
	StateChecking                 // asking GitHub
	StateDownloading              // fetching and verifying the new version
	StateReady                    // downloaded, verified, self-tested
	StateManual                   // a newer version exists but must be installed by hand
	StateError                    // the last check failed
)

// Status is what the UI shows.
type Status struct {
	State          State
	DisabledReason string
	Current        string
	Version        string // the new version (Ready, Manual, Downloading)
	LastCheck      time.Time
	LastResult     string // one plain sentence
	ReleaseURL     string // for Manual
	Auto           bool
	// InstallError says why the last attempt to install failed (the update is
	// still ready and the old version unchanged).
	InstallError string
}

// Options configure an Updater. Only Version and ExePath are required.
type Options struct {
	Version string
	ExePath string
	// Disabled, if not empty, turns updating off with this reason.
	Disabled string
	// Keys defaults to the embedded trusted keys.
	Keys []ed25519.PublicKey
	// InRoom limits the download rate while true.
	InRoom   func() bool
	OnChange func()
	Auto     bool

	// Test hooks.
	Policy       *Policy
	Transport    http.RoundTripper
	API          string
	DownloadBase string
	FileTimeout  time.Duration
	SelfTest     func(ctx context.Context, path, version string) error
	SkipPECheck  bool
	FirstDelay   time.Duration
}

// Ready describes a verified update that can be installed.
type Ready struct {
	Manifest Manifest
	Path     string // the staged executable
}

// Updater runs the checks. Safe for concurrent use.
type Updater struct {
	opt     Options
	cur     Version
	curErr  error
	keys    []ed25519.PublicKey
	f       *fetcher
	api     string
	dlBase  string
	selfTst func(ctx context.Context, path, version string) error

	runMu sync.Mutex // one check at a time

	mu     sync.Mutex
	st     Status
	ready  *Ready
	etag   string
	cached *release
	auto   bool
	kick   chan struct{}
}

// New creates an Updater.
func New(opt Options) *Updater {
	u := &Updater{opt: opt, auto: opt.Auto, kick: make(chan struct{}, 1)}
	u.cur, u.curErr = ParseVersion(opt.Version)
	u.keys = opt.Keys
	if u.keys == nil {
		u.keys = trustedKeys
	}
	pol := GitHubPolicy()
	if opt.Policy != nil {
		pol = *opt.Policy
	}
	ft := opt.FileTimeout
	if ft <= 0 {
		ft = fileTimeout
	}
	u.f = &fetcher{client: newClient(pol, opt.Transport), policy: pol, ua: "SquadVoice/" + opt.Version, timeout: ft,
		rate: func() int64 {
			if opt.InRoom != nil && opt.InRoom() {
				return RoomDownloadRate
			}
			return 0
		}}
	u.api, u.dlBase = APIURL, downloadURL
	if opt.API != "" {
		u.api = opt.API
	}
	if opt.DownloadBase != "" {
		u.dlBase = opt.DownloadBase
	}
	u.selfTst = opt.SelfTest
	if u.selfTst == nil {
		u.selfTst = RunSelfTest
	}
	u.st = Status{Current: opt.Version, Auto: opt.Auto}
	switch {
	case opt.Disabled != "":
		u.st.State, u.st.DisabledReason = StateDisabled, opt.Disabled
	case len(u.keys) == 0:
		u.st.State, u.st.DisabledReason = StateDisabled, "This build has no update key, so updates are turned off."
	case u.curErr != nil:
		u.st.State, u.st.DisabledReason = StateDisabled, "This is a development build, so updates are turned off."
	}
	return u
}

// Status returns a snapshot.
func (u *Updater) Status() Status { u.mu.Lock(); defer u.mu.Unlock(); return u.st }

// SetInstallError records (or, with "", clears) why installing failed.
func (u *Updater) SetInstallError(msg string) {
	u.set(func(s *Status) { s.InstallError = msg })
}

// Ready returns the verified update, if there is one.
func (u *Updater) Ready() (Ready, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.ready == nil {
		return Ready{}, false
	}
	return *u.ready, true
}

// SetAuto turns the scheduled checks on or off.
func (u *Updater) SetAuto(on bool) {
	u.mu.Lock()
	u.auto, u.st.Auto = on, on
	u.mu.Unlock()
	select {
	case u.kick <- struct{}{}:
	default:
	}
	u.changed()
}

func (u *Updater) changed() {
	if f := u.opt.OnChange; f != nil {
		f()
	}
}

func (u *Updater) set(f func(*Status)) {
	u.mu.Lock()
	f(&u.st)
	u.mu.Unlock()
	u.changed()
}

type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// Errors.
var (
	ErrDisabled = errors.New("update: updates are turned off")
	ErrBusy     = errors.New("update: a check is already running")
)

// Check looks for an update once. It returns nil both when up to date and
// when an update was found; read Status. It never runs twice at once.
func (u *Updater) Check(ctx context.Context) error {
	if !u.runMu.TryLock() {
		return ErrBusy
	}
	defer u.runMu.Unlock()
	st := u.Status()
	if st.State == StateDisabled {
		return ErrDisabled
	}
	if _, ok := u.Ready(); ok {
		return nil
	}
	u.set(func(s *Status) { s.State = StateChecking })
	err := u.check(ctx)
	u.set(func(s *Status) {
		s.LastCheck = time.Now()
		if err != nil {
			s.State, s.LastResult = StateError, "Could not check for updates: "+friendly(err)
			s.Version = ""
		}
	})
	return err
}

func friendly(err error) string {
	var he *httpStatusError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "the server was too slow."
	case errors.As(err, &he):
		return fmt.Sprintf("GitHub answered HTTP %d.", he.code)
	case errors.Is(err, ErrSignature):
		return "the update's signature is not valid, so it was ignored."
	case errors.Is(err, ErrManifest):
		return "the update's description was not acceptable."
	}
	return err.Error()
}

func (u *Updater) check(ctx context.Context) error {
	rel, err := u.latestRelease(ctx)
	if err != nil {
		return err
	}
	if rel.Draft || rel.Prerelease {
		u.upToDate()
		return nil
	}
	m, err := u.releaseManifest(ctx, rel)
	if err != nil {
		return err
	}
	if tv, err := ParseVersion(rel.Tag[1:]); err == nil && tv.Compare(u.cur) <= 0 {
		u.upToDate()
		return nil
	}
	if _, err := m.Validate(u.cur); err != nil {
		return err
	}
	if m.Tag != rel.Tag {
		return fmt.Errorf("%w: tag differs from the release", ErrManifest)
	}
	exe := u.opt.ExePath
	if m.NeedsManual(u.cur) || !DirWritable(filepath.Dir(exe)) {
		reason := "A new version (" + m.Version + ") is available. Download it from the release page."
		u.set(func(s *Status) {
			s.State, s.Version, s.ReleaseURL, s.LastResult = StateManual, m.Version, ReleasePageURL(m.Tag), reason
		})
		return nil
	}
	return u.fetchAndStage(ctx, rel, m)
}

func (u *Updater) upToDate() {
	u.set(func(s *Status) {
		s.State, s.Version, s.LastResult = StateIdle, "", "You have the latest version."
	})
}

func (u *Updater) latestRelease(ctx context.Context) (*release, error) {
	hdr := http.Header{"Accept": {"application/vnd.github+json"}}
	u.mu.Lock()
	if u.etag != "" && u.cached != nil {
		hdr.Set("If-None-Match", u.etag)
	}
	cached := u.cached
	u.mu.Unlock()
	body, resp, notMod, err := u.f.getBytes(ctx, u.api, maxAPISize, hdr)
	if err != nil {
		return nil, err
	}
	if notMod {
		return cached, nil
	}
	var rel release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, errors.New("update: unreadable answer from GitHub")
	}
	if !tagRE.MatchString(rel.Tag) {
		return nil, fmt.Errorf("%w: release tag", ErrManifest)
	}
	u.mu.Lock()
	u.cached, u.etag = &rel, resp.Header.Get("ETag")
	u.mu.Unlock()
	return &rel, nil
}

// assetURL finds the asset by exact name (exactly once) and requires its URL
// to be the one built from the tag, so the API cannot point elsewhere.
func (u *Updater) assetURL(rel *release, name string) (string, error) {
	found := ""
	for _, a := range rel.Assets {
		if a.Name == name {
			if found != "" {
				return "", fmt.Errorf("%w: duplicate asset %s", ErrManifest, name)
			}
			found = a.URL
		}
	}
	want := u.dlBase + "/" + rel.Tag + "/" + name
	if found == "" || found != want {
		return "", fmt.Errorf("%w: asset %s missing", ErrManifest, name)
	}
	return want, nil
}

func (u *Updater) releaseManifest(ctx context.Context, rel *release) (Manifest, error) {
	mu, err := u.assetURL(rel, AssetManifest)
	if err != nil {
		return Manifest{}, err
	}
	su, err := u.assetURL(rel, AssetSig)
	if err != nil {
		return Manifest{}, err
	}
	if _, err := u.assetURL(rel, AssetExe); err != nil {
		return Manifest{}, err
	}
	mb, _, _, err := u.f.getBytes(ctx, mu, MaxManifestSize, nil)
	if err != nil {
		return Manifest{}, err
	}
	sb, _, _, err := u.f.getBytes(ctx, su, SigSize, nil)
	if err != nil {
		return Manifest{}, err
	}
	// Signature first: nothing in the manifest is looked at before it verifies.
	if err := VerifySignature(u.keys, mb, sb); err != nil {
		return Manifest{}, err
	}
	return Decode(mb)
}

func (u *Updater) fetchAndStage(ctx context.Context, rel *release, m Manifest) error {
	exeURL, err := u.assetURL(rel, AssetExe)
	if err != nil {
		return err
	}
	u.set(func(s *Status) { s.State, s.Version = StateDownloading, m.Version })
	tmp := TempPath(u.opt.ExePath)
	_ = os.Remove(tmp)
	sum, err := u.f.download(ctx, exeURL, tmp, m.Size)
	if err != nil {
		return err
	}
	fail := func(err error) error { _ = os.Remove(tmp); return err }
	if sum != m.SHA256 {
		return fail(errors.New("update: downloaded file does not match the signed hash"))
	}
	if !u.opt.SkipPECheck {
		if err := CheckExecutable(tmp); err != nil {
			return fail(err)
		}
	}
	if err := u.selfTst(ctx, tmp, m.Version); err != nil {
		return fail(err)
	}
	u.mu.Lock()
	u.ready = &Ready{Manifest: m, Path: tmp}
	u.mu.Unlock()
	u.set(func(s *Status) {
		s.State, s.Version, s.LastResult = StateReady, m.Version, "Version "+m.Version+" is ready to install."
	})
	return nil
}

// Run performs the scheduled checks until ctx ends: the first after 30
// seconds, then every 6 hours plus or minus up to 30 minutes, with exponential
// backoff after errors. It does nothing while automatic checks are off.
func (u *Updater) Run(ctx context.Context) {
	delay := FirstCheckDelay
	if u.opt.FirstDelay > 0 {
		delay = u.opt.FirstDelay
	}
	fails := 0
	for {
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-u.kick:
			t.Stop()
			delay = time.Second
			continue
		case <-t.C:
		}
		u.mu.Lock()
		auto := u.auto
		u.mu.Unlock()
		_, ready := u.Ready()
		if !auto || ready || u.Status().State == StateDisabled {
			delay = time.Minute
			continue
		}
		if err := u.Check(ctx); err != nil && !errors.Is(err, ErrBusy) {
			fails++
			delay = min(backoffStart<<min(fails-1, 6), CheckInterval)
			var he *httpStatusError
			if errors.As(err, &he) && he.retry > delay {
				delay = min(he.retry+time.Minute, 24*time.Hour)
			}
			continue
		}
		fails = 0
		delay = CheckInterval + time.Duration(rand.Int64N(int64(2*checkJitter))) - checkJitter
	}
}
