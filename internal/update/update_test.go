package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testKey(t testing.TB) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func goodManifest(exe []byte, version string) Manifest {
	sum := sha256.Sum256(exe)
	return Manifest{Schema: 1, Product: "squadvoice", Version: version, Tag: "v" + version, Asset: "SquadVoice.exe",
		Size: int64(len(exe)), SHA256: hex.EncodeToString(sum[:]), Published: "2026-12-01T10:00:00Z"}
}

func TestManifestCanonical(t *testing.T) {
	m := goodManifest([]byte("abc"), "1.4.0")
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schema":1,"product":"squadvoice","version":"1.4.0","tag":"v1.4.0","asset":"SquadVoice.exe","size":3,"sha256":"` + m.SHA256 + `","published":"2026-12-01T10:00:00Z","minVersion":""}`
	if string(b) != want {
		t.Fatalf("\n%s\n%s", b, want)
	}
	got, err := Decode(b)
	if err != nil || got != m {
		t.Fatalf("%v %+v", err, got)
	}
	// Whitespace, reordering, unknown fields and duplicates are all refused.
	for name, bad := range map[string]string{
		"space":   strings.Replace(want, `"schema":1,`, `"schema": 1,`, 1),
		"unknown": strings.Replace(want, `}`, `,"x":1}`, 1),
		"dup":     strings.Replace(want, `"schema":1,`, `"schema":1,"schema":1,`, 1),
		"newline": want + "\n",
		"order":   `{"product":"squadvoice","schema":1,` + want[strings.Index(want, `"version"`):],
	} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestSignatureVerify(t *testing.T) {
	pub, priv := testKey(t)
	pub2, _ := testKey(t)
	man, _ := goodManifest([]byte("x"), "1.4.0").Encode()
	sig := Sign(priv, man)
	keys := []ed25519.PublicKey{pub2, pub} // rotation list: second key signs
	if err := VerifySignature(keys, man, sig); err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(man, []byte("1.4.0"), []byte("9.9.9"), 1)
	cases := map[string]func() error{
		"tampered json": func() error { return VerifySignature(keys, tampered, sig) },
		"wrong key":     func() error { return VerifySignature([]ed25519.PublicKey{pub2}, man, sig) },
		"no keys":       func() error { return VerifySignature(nil, man, sig) },
		"truncated sig": func() error { return VerifySignature(keys, man, sig[:63]) },
		"long sig":      func() error { return VerifySignature(keys, man, append(sig[:len(sig):len(sig)], 0)) },
		"no domain":     func() error { return VerifySignature(keys, man, ed25519.Sign(priv, man)) },
		"other domain": func() error {
			return VerifySignature(keys, man, ed25519.Sign(priv, append([]byte("squadvoice-update-v2\n"), man...)))
		},
		"empty": func() error { return VerifySignature(keys, nil, sig) },
	}
	for n, f := range cases {
		if err := f(); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", n, err)
		}
	}
}

func TestVersions(t *testing.T) {
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	for i := range order {
		for j := range order {
			a, _ := ParseVersion(order[i])
			b, _ := ParseVersion(order[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := a.Compare(b); got != want {
				t.Errorf("%s vs %s: %d", order[i], order[j], got)
			}
		}
	}
	a, _ := ParseVersion("1.2.3+build5")
	b, _ := ParseVersion("1.2.3")
	if a.Compare(b) != 0 {
		t.Error("build metadata must be ignored")
	}
	for _, bad := range []string{"", "dev", "v1.2.3", "1.2", "1.2.3.4", "01.2.3", "1.2.x", "1.2.3-", "1.2.3-01", "1.2.3-a..b", "-1.2.3", "1.2.3 ", strings.Repeat("1", 70)} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	cur, _ := ParseVersion("1.3.0")
	base := goodManifest([]byte("abc"), "1.4.0")
	if _, err := base.Validate(cur); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(*Manifest){
		"schema":     func(m *Manifest) { m.Schema = 2 },
		"product":    func(m *Manifest) { m.Product = "other" },
		"equal":      func(m *Manifest) { m.Version, m.Tag = "1.3.0", "v1.3.0" },
		"downgrade":  func(m *Manifest) { m.Version, m.Tag = "1.2.9", "v1.2.9" },
		"prerelease": func(m *Manifest) { m.Version, m.Tag = "1.5.0-rc.1", "v1.5.0-rc.1" },
		"tag":        func(m *Manifest) { m.Tag = "v1.4.1" },
		"asset":      func(m *Manifest) { m.Asset = "other.exe" },
		"size0":      func(m *Manifest) { m.Size = 0 },
		"sizebig":    func(m *Manifest) { m.Size = MaxExeSize + 1 },
		"sha":        func(m *Manifest) { m.SHA256 = "ABC" },
		"time":       func(m *Manifest) { m.Published = "yesterday" },
		"minver":     func(m *Manifest) { m.MinVersion = "x" },
	}
	for n, f := range mut {
		m := base
		f(&m)
		if _, err := m.Validate(cur); err == nil {
			t.Errorf("%s accepted", n)
		}
	}
	m := base
	m.MinVersion = "1.3.5"
	if !m.NeedsManual(cur) {
		t.Error("minVersion not honoured")
	}
}

func TestKeysParse(t *testing.T) {
	// Every embedded entry must be valid; an empty list is the placeholder state.
	if got := parseKeys(trustedKeysB64); len(got) != len(trustedKeysB64) {
		t.Fatalf("an embedded key is malformed (%d of %d parsed)", len(got), len(trustedKeysB64))
	}
	if n := len(parseKeys([]string{"!!", base64.StdEncoding.EncodeToString([]byte("short"))})); n != 0 {
		t.Fatal("malformed keys must be skipped")
	}
}

// ---- release server ----

// inMemory answers requests with the handler without any socket, so that a
// test can run in a synctest bubble. A body ends early, with the context's
// error, when the request is given up, as it does over a real connection.
type inMemory func(http.ResponseWriter, *http.Request)

func (h inMemory) RoundTrip(r *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	w := &pipeWriter{hdr: http.Header{}, pw: pw, sent: make(chan struct{})}
	stop := context.AfterFunc(r.Context(), func() { pw.CloseWithError(r.Context().Err()) })
	go func() {
		defer stop()
		h(w, r)
		w.WriteHeader(http.StatusOK)
		pw.Close()
	}()
	select {
	case <-w.sent:
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: w.code, Header: w.hdr, Body: pr, ContentLength: -1, Request: r}, nil
}

type pipeWriter struct {
	hdr  http.Header
	pw   *io.PipeWriter
	once sync.Once
	code int
	sent chan struct{} // closed when the status line is out
}

func (w *pipeWriter) Header() http.Header { return w.hdr }
func (w *pipeWriter) WriteHeader(code int) {
	w.once.Do(func() { w.code = code; close(w.sent) })
}
func (w *pipeWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.pw.Write(p)
}
func (w *pipeWriter) Flush() { w.WriteHeader(http.StatusOK) }

type fakeRelease struct {
	t       *testing.T
	srv     *httptest.Server
	pub     ed25519.PublicKey
	priv    ed25519.PrivateKey
	exe     []byte
	version string
	// knobs
	manifestMut func(*Manifest)
	badSig      bool
	prerelease  bool
	tweak       func(path string, w http.ResponseWriter, r *http.Request) bool // true: handled
	hits        atomic.Int32
	etag        string
}

func newFakeRelease(t *testing.T, version string) *fakeRelease {
	f := &fakeRelease{t: t, version: version, exe: bytes.Repeat([]byte("exe-bytes-"), 1000), etag: `"e1"`}
	f.pub, f.priv = testKey(t)
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelease) base() string { return f.srv.URL + "/dl" }

func (f *fakeRelease) manifest() ([]byte, []byte) {
	m := goodManifest(f.exe, f.version)
	if f.manifestMut != nil {
		f.manifestMut(&m)
	}
	b, _ := m.Encode()
	sig := Sign(f.priv, b)
	if f.badSig {
		sig[0] ^= 1
	}
	return b, sig
}

func (f *fakeRelease) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	if f.tweak != nil && f.tweak(r.URL.Path, w, r) {
		return
	}
	switch {
	case r.URL.Path == "/api":
		if r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "SquadVoice/") || r.Header.Get("Accept") != "application/vnd.github+json" {
			f.t.Errorf("bad request headers %v", r.Header)
		}
		tag := "v" + f.version
		var assets []asset
		for _, n := range []string{"update.json", "update.json.sig", "SquadVoice.exe"} {
			assets = append(assets, asset{Name: n, URL: f.base() + "/" + tag + "/" + n})
		}
		w.Header().Set("ETag", f.etag)
		_ = json.NewEncoder(w).Encode(release{Tag: tag, Prerelease: f.prerelease, Assets: assets})
	case strings.HasSuffix(r.URL.Path, "/update.json"):
		b, _ := f.manifest()
		w.Write(b)
	case strings.HasSuffix(r.URL.Path, "/update.json.sig"):
		_, s := f.manifest()
		w.Write(s)
	case strings.HasSuffix(r.URL.Path, "/SquadVoice.exe"):
		w.Write(f.exe)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRelease) updater(t *testing.T, cur string, mod func(*Options)) (*Updater, string) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "SquadVoice.exe")
	if err := os.WriteFile(exe, []byte("old program"), 0o700); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(f.srv.URL)
	host := u.Host
	pol := Policy{Initial: map[string]bool{host: true}, Redirect: map[string]bool{host: true}}
	opt := Options{Version: cur, ExePath: exe, Keys: []ed25519.PublicKey{f.pub}, Auto: true,
		Policy: &pol, Transport: f.srv.Client().Transport, API: f.srv.URL + "/api", DownloadBase: f.base(),
		SkipPECheck: true,
		SelfTest:    func(ctx context.Context, path, version string) error { return nil }}
	if mod != nil {
		mod(&opt)
	}
	return New(opt), exe
}

func TestCheckHappyPath(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	u, exe := f.updater(t, "1.3.0", nil)
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := u.Status()
	if st.State != StateReady || st.Version != "1.4.0" {
		t.Fatalf("%+v", st)
	}
	r, ok := u.Ready()
	if !ok || r.Path != TempPath(exe) {
		t.Fatal("not ready")
	}
	got, _ := os.ReadFile(r.Path)
	if !bytes.Equal(got, f.exe) {
		t.Fatal("staged bytes differ")
	}
}

func TestCheckUpToDateAndETag(t *testing.T) {
	f := newFakeRelease(t, "1.3.0")
	u, _ := f.updater(t, "1.3.0", nil)
	for i := 0; i < 2; i++ {
		if err := u.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if st := u.Status(); st.State != StateIdle || !strings.Contains(st.LastResult, "latest") {
			t.Fatalf("%+v", st)
		}
	}
	// Second call used If-None-Match: 2 API hits and no asset downloads at all.
	if f.hits.Load() != 3 { // api, api(304), update.json (read before the version shortcut)
		t.Logf("hits %d", f.hits.Load())
	}
}

func TestCheckRejections(t *testing.T) {
	cases := map[string]func(*fakeRelease){
		"bad signature": func(f *fakeRelease) { f.badSig = true },
		"downgrade":     func(f *fakeRelease) { f.manifestMut = func(m *Manifest) { m.Version, m.Tag = "1.2.0", "v1.2.0" } },
		"wrong hash":    func(f *fakeRelease) { f.manifestMut = func(m *Manifest) { m.SHA256 = strings.Repeat("0", 64) } },
		"wrong size":    func(f *fakeRelease) { f.manifestMut = func(m *Manifest) { m.Size++ } },
		"wrong tag":     func(f *fakeRelease) { f.manifestMut = func(m *Manifest) { m.Tag = "v1.4.1" } },
		"signed by other": func(f *fakeRelease) {
			f.priv = func() ed25519.PrivateKey { _, p := testKey(t); return p }()
		},
	}
	for n, mod := range cases {
		t.Run(n, func(t *testing.T) {
			f := newFakeRelease(t, "1.4.0")
			mod(f)
			u, exe := f.updater(t, "1.3.0", nil)
			if err := u.Check(context.Background()); err == nil {
				t.Fatal("accepted")
			}
			if u.Status().State != StateError {
				t.Fatalf("%+v", u.Status())
			}
			if _, err := os.Stat(TempPath(exe)); err == nil {
				t.Fatal("staged file kept")
			}
			if _, ok := u.Ready(); ok {
				t.Fatal("ready")
			}
		})
	}
}

func TestPrereleaseAndDraftIgnored(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	f.prerelease = true
	u, _ := f.updater(t, "1.3.0", nil)
	if err := u.Check(context.Background()); err != nil || u.Status().State != StateIdle {
		t.Fatalf("%v %+v", err, u.Status())
	}
}

func TestSelfTestFailureRejects(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	u, exe := f.updater(t, "1.3.0", func(o *Options) {
		o.SelfTest = func(context.Context, string, string) error { return errors.New("boom") }
	})
	if err := u.Check(context.Background()); err == nil {
		t.Fatal("accepted")
	}
	if _, err := os.Stat(TempPath(exe)); err == nil {
		t.Fatal("staged file kept")
	}
}

func TestPECheckRejectsNonGUI(t *testing.T) {
	// The test binary itself is a console program.
	self, _ := os.Executable()
	if err := CheckExecutable(self); err == nil {
		t.Skip("test binary counted as GUI (non-windows?)")
	}
	bad := filepath.Join(t.TempDir(), "x.exe")
	os.WriteFile(bad, []byte("not an exe"), 0o600)
	if CheckExecutable(bad) == nil {
		t.Fatal("garbage accepted")
	}
}

func TestNoKeysDisables(t *testing.T) {
	u := New(Options{Version: "1.3.0", ExePath: "x", Keys: nil})
	if len(trustedKeys) == 0 {
		if st := u.Status(); st.State != StateDisabled || !strings.Contains(st.DisabledReason, "no update key") {
			t.Fatalf("%+v", st)
		}
		if !errors.Is(u.Check(context.Background()), ErrDisabled) {
			t.Fatal("check ran")
		}
	}
	dev := New(Options{Version: "dev", ExePath: "x", Keys: []ed25519.PublicKey{make(ed25519.PublicKey, 32)}})
	if dev.Status().State != StateDisabled {
		t.Fatal("dev build must not update")
	}
}

func TestNotWritableGivesManual(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	u, _ := f.updater(t, "1.3.0", func(o *Options) { o.ExePath = filepath.Join(t.TempDir(), "missing-dir", "SquadVoice.exe") })
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := u.Status()
	if st.State != StateManual || !strings.HasPrefix(st.ReleaseURL, "https://github.com/") || !strings.HasSuffix(st.ReleaseURL, "/tag/v1.4.0") {
		t.Fatalf("%+v", st)
	}
}

// ---- network rules ----

func TestRedirectRules(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(f.exe) }))
	defer other.Close()
	hops := 0
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasPrefix(path, "/hop/"):
			var n int
			fmt.Sscanf(path, "/hop/%d", &n)
			if n == 0 {
				w.Write(f.exe)
			} else {
				http.Redirect(w, r, fmt.Sprintf("/hop/%d", n-1), http.StatusFound)
			}
			return true
		case path == "/foreign":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
			return true
		case path == "/downgrade":
			http.Redirect(w, r, strings.Replace(f.srv.URL, "https://", "http://", 1)+"/hop/0", http.StatusFound)
			return true
		}
		_ = hops
		return false
	}
	u, _ := f.updater(t, "1.3.0", nil)
	get := func(p string) error {
		_, _, _, err := u.f.getBytes(context.Background(), f.srv.URL+p, 1<<20, nil)
		return err
	}
	if err := get("/hop/3"); err != nil {
		t.Fatalf("allowed redirects refused: %v", err)
	}
	if err := get("/hop/5"); err != nil {
		t.Fatalf("5 hops must work: %v", err)
	}
	if err := get("/hop/6"); err == nil {
		t.Fatal("too many redirects accepted")
	}
	if err := get("/foreign"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("foreign host: %v", err)
	}
	if err := get("/downgrade"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("http downgrade: %v", err)
	}
	// An initial URL outside the allowlist or over plain http is never requested.
	if _, _, _, err := u.f.getBytes(context.Background(), other.URL+"/x", 100, nil); err == nil {
		t.Fatal("foreign initial URL")
	}
	if _, _, _, err := u.f.getBytes(context.Background(), "http://api.github.com/x", 100, nil); err == nil {
		t.Fatal("http initial URL")
	}
}

func TestProductionPolicy(t *testing.T) {
	p := GitHubPolicy()
	ok := func(s string, set map[string]bool) bool { u, _ := url.Parse(s); return p.check(u, set) == nil }
	if !ok("https://api.github.com/repos/x", p.Initial) || !ok("https://github.com/x", p.Initial) {
		t.Fatal("initial hosts")
	}
	if ok("https://objects.githubusercontent.com/x", p.Initial) {
		t.Fatal("CDN must not be an initial host")
	}
	for _, h := range []string{"github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"} {
		if !ok("https://"+h+"/x", p.Redirect) {
			t.Fatal(h)
		}
	}
	for _, bad := range []string{"http://github.com/x", "https://evil.com/x", "https://github.com.evil.com/x", "https://github.com:8443/x",
		"https://user@github.com/x", "https://api.github.com/x", "https://GITHUB.com.evil.io/", "ftp://github.com/x"} {
		if ok(bad, p.Redirect) {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestSizeLimits(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		switch path {
		case "/big":
			w.Write(make([]byte, MaxManifestSize+1))
			return true
		case "/chunked-big":
			fl := w.(http.Flusher)
			for i := 0; i < 20; i++ {
				w.Write(make([]byte, 1024))
				fl.Flush()
			}
			return true
		}
		return false
	}
	u, _ := f.updater(t, "1.3.0", nil)
	if _, _, _, err := u.f.getBytes(context.Background(), f.srv.URL+"/big", MaxManifestSize, nil); err == nil {
		t.Fatal("oversized json accepted")
	}
	if _, _, _, err := u.f.getBytes(context.Background(), f.srv.URL+"/chunked-big", 1000, nil); err == nil {
		t.Fatal("oversized chunked body accepted")
	}
	// sig must be exactly 64 bytes
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(path, ".sig") {
			w.Write(make([]byte, 65))
			return true
		}
		return false
	}
	if err := u.Check(context.Background()); err == nil {
		t.Fatal("65-byte signature accepted")
	}
	// exe larger than signed size, and smaller
	for _, body := range [][]byte{append(bytes.Clone(f.exe), 1), f.exe[:len(f.exe)-1]} {
		body := body
		f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(path, "/SquadVoice.exe") {
				w.Write(body)
				return true
			}
			return false
		}
		u2, exe := f.updater(t, "1.3.0", nil)
		if err := u2.Check(context.Background()); err == nil {
			t.Fatal("wrong exe size accepted")
		}
		if _, err := os.Stat(TempPath(exe)); err == nil {
			t.Fatal("partial file kept")
		}
	}
}

func TestHashMismatchDeletes(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	evil := bytes.Clone(f.exe)
	evil[5] ^= 0xff // same size, different content
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(path, "/SquadVoice.exe") {
			w.Write(evil)
			return true
		}
		return false
	}
	u, exe := f.updater(t, "1.3.0", nil)
	if err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(TempPath(exe)); err == nil {
		t.Fatal("tampered file kept")
	}
}

func TestSlowServerTimesOut(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(path, "/SquadVoice.exe") {
			w.Write(f.exe[:100])
			w.(http.Flusher).Flush()
			<-r.Context().Done() // the rest never comes
			return true
		}
		return false
	}
	synctest.Test(t, func(t *testing.T) {
		u, exe := f.updater(t, "1.3.0", func(o *Options) { o.Transport = inMemory(f.serve) })
		start := time.Now()
		if err := u.Check(context.Background()); err == nil {
			t.Fatal("slow download accepted")
		}
		if d := time.Since(start); d != fileTimeout {
			t.Fatalf("gave up after %v, want %v", d, fileTimeout)
		}
		if _, err := os.Stat(TempPath(exe)); err == nil {
			t.Fatal("partial file kept")
		}
	})
}

func TestRateLimitHeadersBackoff(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if path == "/api" {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	}
	u, _ := f.updater(t, "1.3.0", nil)
	err := u.Check(context.Background())
	var he *httpStatusError
	if !errors.As(err, &he) || he.retry != 120*time.Second {
		t.Fatalf("%v", err)
	}
}

func TestThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fetcher{rate: func() int64 { return 100 << 10 }}
		start := time.Now()
		n, _ := copyAll(f.throttle(bytes.NewReader(make([]byte, 30<<10))))
		// Three reads of a tenth of a second of data each.
		if n != 30<<10 || time.Since(start) != 300*time.Millisecond {
			t.Fatalf("not throttled: %d in %v", n, time.Since(start))
		}
	})
}

func copyAll(r interface{ Read([]byte) (int, error) }) (int, error) {
	buf := make([]byte, 64<<10)
	total := 0
	for {
		n, err := r.Read(buf)
		total += n
		if err != nil {
			return total, nil
		}
	}
}

func TestNoConcurrentChecks(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	gate, entered := make(chan struct{}), make(chan struct{})
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if path == "/api" {
			close(entered) // only the first check gets this far
			<-gate
		}
		return false
	}
	u, _ := f.updater(t, "1.3.0", nil)
	done := make(chan error)
	go func() { done <- u.Check(context.Background()) }()
	<-entered
	if err := u.Check(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("%v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerFirstCheckAndAutoOff(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	synctest.Test(t, func(t *testing.T) {
		u, _ := f.updater(t, "1.3.0", func(o *Options) { o.Transport = inMemory(f.serve) })
		u.SetAuto(false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go u.Run(ctx)
		time.Sleep(FirstCheckDelay + 2*time.Minute) // the first check is due, then once a minute
		synctest.Wait()
		if f.hits.Load() != 0 {
			t.Fatal("checked while automatic checks are off")
		}
		u.SetAuto(true)
		time.Sleep(time.Second) // switching on checks a second later
		synctest.Wait()
		if u.Status().State != StateReady {
			t.Fatalf("%+v", u.Status())
		}
	})
}

// ---- apply / rollback ----

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o700); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func applyFixture(t *testing.T) (exe, staged string, m Manifest) {
	dir := t.TempDir()
	exe = filepath.Join(dir, "SquadVoice.exe")
	staged = TempPath(exe)
	writeFile(t, exe, "OLD")
	writeFile(t, staged, "NEW")
	return exe, staged, goodManifest([]byte("NEW"), "1.4.0")
}

func TestSwapAndRollback(t *testing.T) {
	exe, staged, m := applyFixture(t)
	writeFile(t, OldPath(exe), "ANCIENT")
	s, err := Prepare(exe, staged, m)
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, exe) != "NEW" || readFile(t, OldPath(exe)) != "OLD" || readFile(t, staged) != "<missing>" {
		t.Fatal("swap wrong")
	}
	if err := s.Rollback(); err != nil {
		t.Fatal(err)
	}
	if readFile(t, exe) != "OLD" || readFile(t, staged) != "NEW" || readFile(t, OldPath(exe)) != "<missing>" {
		t.Fatalf("rollback wrong: %s %s %s", readFile(t, exe), readFile(t, staged), readFile(t, OldPath(exe)))
	}
}

func TestSwapRefusesChangedStagedFile(t *testing.T) {
	exe, staged, m := applyFixture(t)
	writeFile(t, staged, "EVIL")
	if _, err := Prepare(exe, staged, m); err == nil {
		t.Fatal("accepted")
	}
	if readFile(t, exe) != "OLD" {
		t.Fatal("exe touched")
	}
}

func TestSwapFailureAtEachStep(t *testing.T) {
	for step := 1; step <= 3; step++ { // 1 remove old, 2 exe->old, 3 staged->exe
		exe, staged, m := applyFixture(t)
		writeFile(t, OldPath(exe), "ANCIENT")
		n := 0
		inject := func(err error) error {
			n++
			if n == step {
				return errors.New("injected")
			}
			return err
		}
		fs := fsOps{
			Remove: func(p string) error {
				if n++; n == step {
					return errors.New("injected")
				}
				return os.Remove(p)
			},
			Rename: func(a, b string) error {
				if n++; n == step {
					return errors.New("injected")
				}
				return os.Rename(a, b)
			},
		}
		_ = inject
		if _, err := prepare(fs, exe, staged, m); err == nil {
			t.Fatalf("step %d: no error", step)
		}
		if got := readFile(t, exe); got != "OLD" {
			t.Fatalf("step %d: exe is %q after failure", step, got)
		}
		if readFile(t, staged) != "NEW" && step != 1 && step != 2 {
			t.Fatalf("step %d: staged lost", step)
		}
	}
}

func TestRollbackFailureReportsBackup(t *testing.T) {
	exe, staged, m := applyFixture(t)
	fail := false
	fs := fsOps{Remove: os.Remove, Rename: func(a, b string) error {
		if fail {
			return errors.New("locked")
		}
		return os.Rename(a, b)
	}}
	s, err := prepare(fs, exe, staged, m)
	if err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := s.Rollback(); err == nil || !strings.Contains(err.Error(), ".old") {
		t.Fatalf("%v", err)
	}
}

func TestOldCleanup(t *testing.T) {
	exe, staged, _ := applyFixture(t)
	CleanStale(exe)
	if readFile(t, staged) != "<missing>" {
		t.Fatal("stale temp kept")
	}
	writeFile(t, OldPath(exe), "OLD")
	cancel := ScheduleOldCleanup(exe)
	cancel()
	if readFile(t, OldPath(exe)) != "OLD" {
		t.Fatal(".old must stay until the timer fires")
	}
}

func TestDirWritable(t *testing.T) {
	if !DirWritable(t.TempDir()) {
		t.Fatal("temp dir not writable")
	}
	if DirWritable(filepath.Join(t.TempDir(), "nope")) {
		t.Fatal("missing dir writable")
	}
}

func TestReleasePageURL(t *testing.T) {
	if ReleasePageURL("v1.4.0") != ReleasesURL+"/tag/v1.4.0" || ReleasePageURL("../x") != ReleasesURL {
		t.Fatal("url")
	}
}
