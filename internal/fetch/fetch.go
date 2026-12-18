// Package fetch is the one HTTP client shale uses, for Galaxy, the Python index and the uv
// download. Every request has a deadline and is retried when the server is
// busy or the connection drops.
package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

var (
	// ErrNotFound is wrapped by the error for a 404 answer.
	ErrNotFound = errors.New("not found")
	// ErrUnavailable is wrapped by the error when every retry failed on a
	// busy server, a dropped connection or a timeout.
	ErrUnavailable = errors.New("unavailable")
)

// Limits. Vars so tests can shorten them.
var (
	apiTimeout    = 60 * time.Second // a whole API answer, per attempt
	idleTimeout   = 30 * time.Second // a download that sends nothing for this long
	backoff       = []time.Duration{time.Second, 4 * time.Second, 10 * time.Second}
	maxRetryAfter = 30 * time.Second
)

// Client makes GET requests. Auth, when set, is the Authorization header; it
// is sent only to AuthURL's scheme and host, and never over plain http to a
// host that is not loopback. A redirect from https to http is refused, and a
// redirect that leaves AuthURL's host drops the header. HTTP replaces the
// underlying client (tests).
type Client struct {
	Auth, AuthURL string
	HTTP          *http.Client

	once sync.Once
	hc   *http.Client
}

func (c *Client) client() *http.Client {
	c.once.Do(func() {
		var hc http.Client
		if c.HTTP != nil {
			hc = *c.HTTP
		}
		hc.CheckRedirect = c.checkRedirect
		c.hc = &hc
	})
	return c.hc
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if prev := via[len(via)-1]; prev.URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect from %s to %s: it would downgrade https to plain %s", prev.URL.Redacted(), req.URL.Redacted(), req.URL.Scheme)
	}
	if !c.authHost(req.URL) {
		req.Header.Del("Authorization")
	}
	return nil
}

func (c *Client) authHost(u *url.URL) bool {
	a, err := url.Parse(c.AuthURL)
	return c.Auth != "" && err == nil && a.Scheme == u.Scheme && a.Host == u.Host
}

// statusError is a non-2xx answer other than 404.
type statusError struct {
	url        string
	code       int
	status     string
	retryAfter time.Duration
}

func (e *statusError) Error() string { return fmt.Sprintf("GET %s: %s", e.url, e.status) }

// get sends one request and returns a 2xx response.
func (c *Client) get(ctx context.Context, u, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.authHost(req.URL) {
		if req.URL.Scheme != "https" && !isLoopback(req.URL.Hostname()) {
			return nil, fmt.Errorf("refusing to send a token over plain %s to %s", req.URL.Scheme, req.URL.Host)
		}
		req.Header.Set("Authorization", c.Auth)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("GET %s: %w", req.URL.Redacted(), ErrNotFound)
	}
	return nil, &statusError{url: req.URL.Redacted(), code: resp.StatusCode, status: resp.Status, retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// retryAfter reads a Retry-After header: seconds or an HTTP date. 0 when
// absent or unreadable.
func retryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	if s, err := strconv.Atoi(h); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

var errIdle = errors.New("no data for too long")

// retryable says whether err is worth another attempt, and how long the
// server asked to wait.
func retryable(err error) (bool, time.Duration) {
	var se *statusError
	if errors.As(err, &se) {
		return se.code == http.StatusTooManyRequests || se.code >= 500, min(se.retryAfter, maxRetryAfter)
	}
	var ne net.Error
	return errors.Is(err, errIdle) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		(errors.As(err, &ne) && ne.Timeout()), 0
}

// retry runs attempt until it succeeds, fails for good, or the retries run
// out; the last error then wraps ErrUnavailable.
func retry(ctx context.Context, attempt func() error) error {
	for i := 0; ; i++ {
		err := attempt()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		again, wait := retryable(err)
		if !again {
			return err
		}
		if i == len(backoff) {
			return fmt.Errorf("%w after %d attempts: %w", ErrUnavailable, i+1, err)
		}
		if wait == 0 {
			wait = backoff[i]
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Bytes returns the body at u. Each attempt has apiTimeout for the whole
// answer.
func (c *Client) Bytes(ctx context.Context, u string) ([]byte, error) {
	p, err := c.Page(ctx, u, "")
	return p.Body, err
}

// Page is an answer: its body, its Content-Type, and the URL it came from
// after redirects (relative links in it are relative to that).
type Page struct {
	Body        []byte
	ContentType string
	URL         *url.URL
}

// Page returns the answer at u, asking for accept when it is not "". Each
// attempt has apiTimeout for the whole answer.
func (c *Client) Page(ctx context.Context, u, accept string) (Page, error) {
	var p Page
	err := retry(ctx, func() error {
		actx, cancel := context.WithTimeout(ctx, apiTimeout)
		defer cancel()
		resp, err := c.get(actx, u, accept)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if p.Body, err = io.ReadAll(resp.Body); err != nil {
			return fmt.Errorf("GET %s: %w", u, err)
		}
		p.ContentType, p.URL = resp.Header.Get("Content-Type"), resp.Request.URL
		return nil
	})
	return p, err
}

// Download fetches u to dest and checks that its SHA-256 is sha256hex. It
// writes a temporary file and renames it, and skips the download when dest
// already has that hash. A download that sends nothing for idleTimeout is
// dropped and tried again.
func (c *Client) Download(ctx context.Context, u, sha256hex, dest string) error {
	if h, err := FileHash(dest); err == nil && h == sha256hex {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	var tmp string
	defer func() {
		if tmp != "" {
			os.Remove(tmp)
		}
	}()
	err := retry(ctx, func() error {
		if tmp != "" {
			os.Remove(tmp)
		}
		f, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".*.tmp")
		if err != nil {
			return err
		}
		tmp = f.Name()
		err = c.download(ctx, u, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
	if err != nil {
		return err
	}
	if got, err := FileHash(tmp); err != nil || got != sha256hex {
		return fmt.Errorf("checksum mismatch for %s: expected sha256 %s, got %s", u, sha256hex, got)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	tmp = ""
	return nil
}

func (c *Client) download(ctx context.Context, u string, w io.Writer) error {
	actx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(idleTimeout, func() { cancel(errIdle) })
	defer timer.Stop()
	wrap := func(err error) error {
		if context.Cause(actx) == errIdle {
			return fmt.Errorf("GET %s: %w", u, errIdle)
		}
		return err
	}
	resp, err := c.get(actx, u, "")
	if err != nil {
		return wrap(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, idleReader{resp.Body, timer}); err != nil {
		return wrap(fmt.Errorf("GET %s: %w", u, err))
	}
	return nil
}

// idleReader restarts the idle timer whenever data arrives.
type idleReader struct {
	r io.Reader
	t *time.Timer
}

func (r idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.t.Reset(idleTimeout)
	}
	return n, err
}

// FileHash is the hex SHA-256 of the file at path.
func FileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
