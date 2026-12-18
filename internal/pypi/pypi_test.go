package pypi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestWheelCompatible(t *testing.T) {
	arm := Target{12, "aarch64", 39}
	rows := []struct {
		file string
		t    Target
		want bool
	}{
		{"cffi-2.1.1-cp312-cp312-manylinux2014_aarch64.manylinux_2_17_aarch64.whl", arm, true},
		{"cryptography-46.0.0-cp311-abi3-manylinux_2_34_aarch64.whl", arm, true},
		{"cryptography-46.0.0-cp311-abi3-manylinux_2_40_aarch64.whl", arm, false},
		{"pyyaml-6.0.3-cp312-cp312-musllinux_1_1_aarch64.whl", arm, false},
		{"six-1.17.0-py2.py3-none-any.whl", arm, true},
		{"x-1.0-cp313-cp313-manylinux_2_17_aarch64.whl", arm, false},
		{"x-1.0-cp312-cp312-manylinux_2_17_x86_64.whl", arm, false},
		{"x-1.0-cp312-cp312-linux_aarch64.whl", arm, false},
		{"x-1.0-cp39-cp39-manylinux_2_28_x86_64.whl", Target{9, "x86_64", 34}, true},
	}
	for _, r := range rows {
		if got := WheelCompatible(r.file, r.t); got != r.want {
			t.Errorf("WheelCompatible(%q, %+v) = %v, want %v", r.file, r.t, got, r.want)
		}
	}
}

func TestBestPrefersTheMostSpecificWheel(t *testing.T) {
	arm := Target{12, "aarch64", 39}
	files := []string{
		"x-1.0-py3-none-any.whl",
		"x-1.0-cp39-abi3-manylinux_2_28_aarch64.whl",
		"x-1.0-cp312-cp312-manylinux_2_17_aarch64.whl",
		"x-1.0-cp312-cp312-manylinux_2_28_aarch64.whl",
		"x-1.0-cp312-cp312-manylinux_2_28_x86_64.whl",
		"x-1.0.tar.gz",
	}
	if got := Best(files, arm); got != "x-1.0-cp312-cp312-manylinux_2_28_aarch64.whl" {
		t.Errorf("Best = %q", got)
	}
	if got := Best(files[:2], arm); got != "x-1.0-cp39-abi3-manylinux_2_28_aarch64.whl" {
		t.Errorf("Best of any and abi3 = %q", got)
	}
	if got := Best([]string{"x-1.0.tar.gz"}, arm); got != "" {
		t.Errorf("Best of an sdist = %q", got)
	}
}

func TestVersionFromFilename(t *testing.T) {
	rows := map[[2]string]string{
		{"ansible_core-2.20.1-py3-none-any.whl", "ansible-core"}:            "2.20.1",
		{"ansible_core-2.20.1.tar.gz", "ansible-core"}:                      "2.20.1",
		{"ansible-core-2.15.0.tar.gz", "ansible-core"}:                      "2.15.0",
		{"ovirt-engine-sdk-python-4.6.3.tar.gz", "ovirt-engine-sdk-python"}: "4.6.3",
		{"PyYAML-6.0.zip", "pyyaml"}:                                        "6.0",
		{"six-1.17.0-py2.py3-none-any.whl", "other"}:                        "",
		{"six-1.17.0.egg", "six"}:                                           "",
	}
	for in, want := range rows {
		if got := Version(in[0], in[1]); got != want {
			t.Errorf("Version(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestNormalizeName(t *testing.T) {
	if got := NormalizeName("Ruamel_YAML.clib"); got != "ruamel-yaml-clib" {
		t.Errorf("got %q", got)
	}
}

// index is a fake simple index. Projects serve JSON unless html is set;
// file bodies are served under /files/.
type index struct {
	srv   *httptest.Server
	html  bool
	mu    sync.Mutex
	auth  map[string]string // path -> Authorization header seen
	files map[string][]byte // filename -> body
	hash  map[string]string // filename -> sha256 the page claims (default: the body's)
}

func newIndex(t *testing.T) *index {
	t.Helper()
	ix := &index{auth: map[string]string{}, files: map[string][]byte{}, hash: map[string]string{}}
	ix.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ix.mu.Lock()
		ix.auth[r.URL.Path] = r.Header.Get("Authorization")
		ix.mu.Unlock()
		if name, ok := strings.CutPrefix(r.URL.Path, "/files/"); ok {
			w.Write(ix.files[name])
			return
		}
		if r.URL.Path != "/simple/six/" {
			http.NotFound(w, r)
			return
		}
		if !strings.Contains(r.Header.Get("Accept"), "application/vnd.pypi.simple.v1+json") {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		var b strings.Builder
		if ix.html {
			w.Header().Set("Content-Type", "text/html")
			b.WriteString("<html><body>\n")
			for _, n := range slices.Sorted(maps.Keys(ix.files)) {
				fmt.Fprintf(&b, `<a href="../../files/%s#sha256=%s" data-requires-python="&gt;=3.7">%s</a><br/>`+"\n", n, ix.sha(n), n)
			}
			fmt.Fprintf(&b, `<a href="../../files/six-0.9.tar.gz#sha256=00" data-yanked="">six-0.9.tar.gz</a>`)
			w.Write([]byte(b.String()))
			return
		}
		w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
		b.WriteString(`{"meta":{"api-version":"1.1"},"name":"six","files":[`)
		for _, n := range slices.Sorted(maps.Keys(ix.files)) {
			fmt.Fprintf(&b, `{"filename":%q,"url":"/files/%s","hashes":{"sha256":%q},"requires-python":">=3.7","yanked":false},`, n, n, ix.sha(n))
		}
		b.WriteString(`{"filename":"six-0.9.tar.gz","url":"/files/six-0.9.tar.gz","hashes":{"sha256":"00"},"yanked":"broken"}]}`)
		w.Write([]byte(b.String()))
	}))
	t.Cleanup(ix.srv.Close)
	return ix
}

func (ix *index) sha(name string) string {
	if h, ok := ix.hash[name]; ok {
		return h
	}
	return sum(ix.files[name])
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestFilesAndReleasesJSONAndHTML(t *testing.T) {
	for _, html := range []bool{false, true} {
		ix := newIndex(t)
		ix.html = html
		ix.files["six-1.17.0-py2.py3-none-any.whl"] = []byte("wheel")
		ix.files["six-1.17.0.tar.gz"] = []byte("sdist")
		c := &Client{Index: ix.srv.URL + "/simple"}
		files, err := c.Files(context.Background(), "Six")
		if err != nil {
			t.Fatal(err)
		}
		want := File{"six-1.17.0-py2.py3-none-any.whl", ix.srv.URL + "/files/six-1.17.0-py2.py3-none-any.whl", sum([]byte("wheel")), ">=3.7", false}
		if len(files) != 3 || !reflect.DeepEqual(files[0], want) || !files[2].Yanked {
			t.Errorf("html=%v: files = %+v", html, files)
		}
		rel, err := c.Releases(context.Background(), "six")
		if err != nil || !reflect.DeepEqual(rel, []Release{{"1.17.0", ">=3.7"}}) {
			t.Errorf("html=%v: releases = %v, %v (the yanked 0.9 must be left out)", html, rel, err)
		}
		if _, err := c.Files(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "nope not found on "+ix.srv.URL+"/simple") {
			t.Errorf("html=%v: missing project: %v", html, err)
		}
	}
}

func TestTokenGoesOnlyToTheIndexHost(t *testing.T) {
	ix := newIndex(t)
	cdn := newIndex(t) // another host serving the file
	cdn.files["six-1.17.0.tar.gz"] = []byte("sdist")
	ix.files["six-1.17.0.tar.gz"] = []byte("sdist")
	c := &Client{Index: ix.srv.URL + "/simple", Token: "alice:s3cret"}
	files, err := c.Files(context.Background(), "six")
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.auth["/simple/six/"]; got != "Basic YWxpY2U6czNjcmV0" {
		t.Errorf("index got Authorization %q", got)
	}
	f := files[0]
	f.URL = cdn.srv.URL + "/files/six-1.17.0.tar.gz"
	if err := c.Download(context.Background(), f, filepath.Join(t.TempDir(), "x")); err != nil {
		t.Fatal(err)
	}
	if got := cdn.auth["/files/six-1.17.0.tar.gz"]; got != "" {
		t.Errorf("another host got Authorization %q", got)
	}
	if u, p := Credentials("tok"); u != "__token__" || p != "tok" {
		t.Errorf("bare token: %q %q", u, p)
	}
}

func TestFetchChecksHashesAndUsesTheCache(t *testing.T) {
	ix := newIndex(t)
	ix.files["six-1.17.0.tar.gz"] = []byte("sdist")
	good := "sha256:" + sum([]byte("sdist"))
	cache := t.TempDir()
	c := &Client{Index: ix.srv.URL + "/simple"}
	p, err := c.Fetch(context.Background(), cache, "six", "six-1.17.0.tar.gz", []string{good})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "sdist" || p != CachePath(cache, sum([]byte("sdist")), "six-1.17.0.tar.gz") {
		t.Errorf("fetched %s = %q", p, b)
	}
	// A cached file is used without the index.
	ix.srv.Close()
	if _, err := (&Client{Index: ix.srv.URL + "/simple"}).Fetch(context.Background(), cache, "six", "six-1.17.0.tar.gz", []string{good}); err != nil {
		t.Errorf("cached fetch: %v", err)
	}

	// A file whose hash is not in shale.lock is not there to fetch.
	ix2 := newIndex(t)
	ix2.files["six-1.17.0.tar.gz"] = []byte("sdist")
	c2 := &Client{Index: ix2.srv.URL + "/simple"}
	if _, err := c2.Fetch(context.Background(), t.TempDir(), "six", "six-1.17.0.tar.gz", []string{"sha256:" + strings.Repeat("0", 64)}); err == nil || !strings.Contains(err.Error(), "with the hash in shale.lock is not on") {
		t.Errorf("hash not on the index: %v", err)
	}
	if _, err := c2.Fetch(context.Background(), t.TempDir(), "six", "six-2.0.tar.gz", []string{good}); err == nil || !strings.Contains(err.Error(), "six-2.0.tar.gz with the hash in shale.lock is not on") {
		t.Errorf("missing file: %v", err)
	}

	// An index that claims the locked hash but serves other bytes.
	ix3 := newIndex(t)
	ix3.files["six-1.17.0.tar.gz"] = []byte("tampered")
	ix3.hash["six-1.17.0.tar.gz"] = sum([]byte("sdist"))
	c3 := &Client{Index: ix3.srv.URL + "/simple"}
	if _, err := c3.Fetch(context.Background(), t.TempDir(), "six", "six-1.17.0.tar.gz", []string{good}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("tampered file: %v", err)
	}
}
