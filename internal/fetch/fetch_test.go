package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fast shortens every limit for one test.
func fast(t *testing.T) {
	t.Helper()
	a, i, b, m := apiTimeout, idleTimeout, backoff, maxRetryAfter
	apiTimeout, idleTimeout = 200*time.Millisecond, 200*time.Millisecond
	backoff = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	maxRetryAfter = 50 * time.Millisecond
	t.Cleanup(func() { apiTimeout, idleTimeout, backoff, maxRetryAfter = a, i, b, m })
}

func TestRetriesBusyServer(t *testing.T) {
	fast(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	b, err := new(Client).Bytes(context.Background(), srv.URL)
	if err != nil || string(b) != "ok" || n.Load() != 3 {
		t.Fatalf("b=%q err=%v requests=%d", b, err, n.Load())
	}
}

func TestGivesUpAfterThreeRetries(t *testing.T) {
	fast(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, err := new(Client).Bytes(context.Background(), srv.URL)
	if !errors.Is(err, ErrUnavailable) || n.Load() != 4 {
		t.Fatalf("err=%v requests=%d", err, n.Load())
	}
}

func TestNotFoundIsNotRetried(t *testing.T) {
	fast(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	_, err := new(Client).Bytes(context.Background(), srv.URL)
	if !errors.Is(err, ErrNotFound) || n.Load() != 1 {
		t.Fatalf("err=%v requests=%d", err, n.Load())
	}
}

func TestAPITimeout(t *testing.T) {
	fast(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer func() { close(release); srv.Close() }()
	start := time.Now()
	_, err := new(Client).Bytes(context.Background(), srv.URL)
	if !errors.Is(err, ErrUnavailable) || time.Since(start) > 5*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

// A download that stalls halfway is dropped and started again.
func TestDownloadStallIsRetried(t *testing.T) {
	fast(t)
	body := []byte(strings.Repeat("x", 4096))
	sum := sha256.Sum256(body)
	var n atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Content-Length", "4096")
			w.Write(body[:100])
			w.(http.Flusher).Flush()
			<-release
			return
		}
		w.Write(body)
	}))
	defer func() { close(release); srv.Close() }()
	dest := filepath.Join(t.TempDir(), "f")
	if err := new(Client).Download(context.Background(), srv.URL, hex.EncodeToString(sum[:]), dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != string(body) || n.Load() != 2 {
		t.Fatalf("len=%d requests=%d", len(b), n.Load())
	}
	if m, _ := filepath.Glob(dest + ".*"); len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}
}

func TestCancelStopsRetrying(t *testing.T) {
	fast(t)
	backoff = []time.Duration{time.Hour}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := new(Client).Bytes(ctx, srv.URL)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
