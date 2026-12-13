package update

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Network limits.
const (
	maxRedirects   = 5
	connectTimeout = 10 * time.Second
	fileTimeout    = 5 * time.Minute
	maxAPISize     = 1 << 20
)

// Policy decides which URLs may be fetched.
type Policy struct {
	// Initial hosts (host[:port], lower case) the first request may go to;
	// Redirect hosts every redirect hop may go to. A bare host means port 443.
	Initial  map[string]bool
	Redirect map[string]bool
	// AllowHTTP is for tests only: a plain http URL is otherwise always refused.
	AllowHTTP bool
}

// GitHubPolicy is the production policy.
func GitHubPolicy() Policy {
	return Policy{
		Initial: map[string]bool{"api.github.com": true, "github.com": true},
		Redirect: map[string]bool{"github.com": true, "objects.githubusercontent.com": true,
			"release-assets.githubusercontent.com": true},
	}
}

var errPolicy = errors.New("update: URL not allowed")

func hostKey(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != "443" {
		return h + ":" + p
	}
	return h
}

func (p Policy) check(u *url.URL, set map[string]bool) error {
	if u.Scheme != "https" && !(p.AllowHTTP && u.Scheme == "http") {
		return fmt.Errorf("%w: scheme %q", errPolicy, u.Scheme)
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: userinfo or fragment", errPolicy)
	}
	if !set[hostKey(u)] {
		return fmt.Errorf("%w: host %q", errPolicy, u.Host)
	}
	return nil
}

// newClient builds the HTTP client: default TLS verification (TLS 1.2+), the
// system proxy setting, a connect timeout, and a redirect check on every hop.
// rt overrides the transport (tests).
func newClient(p Policy, rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: connectTimeout}).DialContext,
			TLSHandshakeTimeout:   connectTimeout,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          2,
			IdleConnTimeout:       30 * time.Second,
		}
	}
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("%w: too many redirects", errPolicy)
			}
			return p.check(req.URL, p.Redirect)
		},
	}
}

// fetcher performs the limited requests the updater needs.
type fetcher struct {
	client  *http.Client
	policy  Policy
	ua      string
	timeout time.Duration
	// rate returns the download limit in bytes per second (0: unlimited).
	rate func() int64
}

type httpStatusError struct {
	code  int
	retry time.Duration
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("update: server answered HTTP %d", e.code)
}

func (f *fetcher) do(ctx context.Context, rawURL string, hdr http.Header) (*http.Response, context.CancelFunc, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	if err := f.policy.check(u, f.policy.Initial); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("User-Agent", f.ua)
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := f.client.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return resp, cancel, nil
}

// getBytes fetches a small body, at most max bytes (more is an error). The
// status must be 200 (or 304 when etag was sent, returned as notModified).
func (f *fetcher) getBytes(ctx context.Context, rawURL string, max int64, hdr http.Header) (body []byte, resp *http.Response, notModified bool, err error) {
	resp, cancel, err := f.do(ctx, rawURL, hdr)
	if err != nil {
		return nil, nil, false, err
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && hdr.Get("If-None-Match") != "" {
		return nil, resp, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp, false, statusErr(resp)
	}
	if resp.ContentLength > max {
		return nil, resp, false, errors.New("update: response too large")
	}
	body, err = io.ReadAll(f.throttle(io.LimitReader(resp.Body, max+1)))
	if err != nil {
		return nil, resp, false, err
	}
	if int64(len(body)) > max {
		return nil, resp, false, errors.New("update: response too large")
	}
	return body, resp, false, nil
}

func statusErr(resp *http.Response) error {
	e := &httpStatusError{code: resp.StatusCode}
	if s := resp.Header.Get("Retry-After"); s != "" {
		var n int
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil && n > 0 {
			e.retry = time.Duration(n) * time.Second
		}
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		var reset int64
		if _, err := fmt.Sscanf(resp.Header.Get("X-RateLimit-Reset"), "%d", &reset); err == nil {
			if d := time.Until(time.Unix(reset, 0)); d > 0 {
				e.retry = d
			}
		}
	}
	return e
}

// download streams a file to path (created exclusively), hashing it, and
// requires exactly size bytes. On any failure the file is removed.
func (f *fetcher) download(ctx context.Context, rawURL, path string, size int64) (sum string, err error) {
	resp, cancel, err := f.do(ctx, rawURL, nil)
	if err != nil {
		return "", err
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", statusErr(resp)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != size {
		return "", errors.New("update: download size differs from the signed size")
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), f.throttle(io.LimitReader(resp.Body, size+1)))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", errors.New("update: download size differs from the signed size")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// throttle limits the read rate to f.rate() bytes per second.
func (f *fetcher) throttle(r io.Reader) io.Reader {
	if f.rate == nil {
		return r
	}
	return &slowReader{r: r, rate: f.rate, last: time.Now()}
}

type slowReader struct {
	r    io.Reader
	rate func() int64
	last time.Time
}

func (s *slowReader) Read(p []byte) (int, error) {
	limit := s.rate()
	if limit <= 0 {
		return s.r.Read(p)
	}
	if max := int(limit / 10); len(p) > max && max > 0 {
		p = p[:max] // at most a tenth of a second of data per read
	}
	n, err := s.r.Read(p)
	if n > 0 {
		want := time.Duration(float64(n) / float64(limit) * float64(time.Second))
		if wait := want - time.Since(s.last); wait > 0 {
			time.Sleep(wait)
		}
		s.last = time.Now()
	}
	return n, err
}
