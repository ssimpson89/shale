package galaxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const plugin = "/api/v3/plugin/ansible/content/published/collections/index/ansible/posix/versions/"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// newServer serves the captured fixtures, rewriting the public host to the
// test server's, and answers /v3/collections/... with a 302 like the real one.
func newServer(t *testing.T, onReq func(*http.Request)) (*httptest.Server, *Client) {
	t.Helper()
	var srv *httptest.Server
	serve := func(w http.ResponseWriter, name string) {
		b := strings.ReplaceAll(string(fixture(t, name)), "https://galaxy.ansible.com", srv.URL)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(b))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if onReq != nil {
			onReq(r)
		}
		p := r.URL.Path
		switch {
		case p == "/api/":
			serve(w, "root.json")
		case p == "/api/v3/collections/ansible/posix/versions/":
			http.Redirect(w, r, plugin+"?"+r.URL.RawQuery, http.StatusFound)
		case p == plugin && r.URL.Query().Get("offset") == "2":
			serve(w, "versions-page2.json")
		case p == plugin && r.URL.Query().Get("offset") == "4":
			_, _ = w.Write([]byte(`{"meta":{"count":79},"links":{"next":null},"data":[]}`))
		case p == plugin:
			serve(w, "versions-page1.json")
		case p == "/api/v3/collections/ansible/posix/versions/2.2.2/":
			http.Redirect(w, r, plugin+"2.2.2/", http.StatusFound)
		case p == plugin+"2.2.2/":
			serve(w, "detail-2.2.2.json")
		default:
			http.NotFound(w, r)
		}
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &Client{Server: srv.URL + "/api/", HTTP: srv.Client()}
}

func TestListVersionsFollowsPages(t *testing.T) {
	_, c := newServer(t, nil)
	vs, err := c.ListVersions(context.Background(), "ansible", "posix")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 4 {
		t.Fatalf("got %d versions, want 4: %v", len(vs), vs)
	}
	if vs[0].Version != "2.2.2" || vs[0].RequiresAnsible != ">=2.16.0" {
		t.Fatalf("first = %+v", vs[0])
	}
}

func TestGetVersion(t *testing.T) {
	_, c := newServer(t, nil)
	d, err := c.GetVersion(context.Background(), "ansible", "posix", "2.2.2")
	if err != nil {
		t.Fatal(err)
	}
	if d.SHA256 != "00a58c5d804c9adc99c3c3dc1b9f2246f4bb5f7337941440e0956f0e31c3b82b" {
		t.Fatalf("sha256 = %s", d.SHA256)
	}
	if len(d.Dependencies) != 0 || d.DownloadURL == "" {
		t.Fatalf("detail = %+v", d)
	}
	if d.Namespace != "ansible" || d.Name != "posix" || d.Version != "2.2.2" || d.RequiresAnsible != ">=2.16.0" {
		t.Fatalf("detail = %+v", d)
	}
}

func TestNotFound(t *testing.T) {
	_, c := newServer(t, nil)
	_, err := c.GetVersion(context.Background(), "ansible", "nope", "1.0.0")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetVersion err = %v", err)
	}
	_, err = c.ListVersions(context.Background(), "ansible", "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListVersions err = %v", err)
	}
}

func TestTokenHeader(t *testing.T) {
	var got string
	_, c := newServer(t, func(r *http.Request) { got = r.Header.Get("Authorization") })
	c.Token = "abc"
	if _, err := c.ListVersions(context.Background(), "ansible", "posix"); err != nil {
		t.Fatal(err)
	}
	if got != "Token abc" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestFollowsRedirect(t *testing.T) {
	var paths []string
	_, c := newServer(t, func(r *http.Request) { paths = append(paths, r.URL.Path) })
	if _, err := c.ListVersions(context.Background(), "ansible", "posix"); err != nil {
		t.Fatal(err)
	}
	var sawV3, sawPlugin bool
	for _, p := range paths {
		sawV3 = sawV3 || p == "/api/v3/collections/ansible/posix/versions/"
		sawPlugin = sawPlugin || p == plugin
	}
	if !sawV3 || !sawPlugin {
		t.Fatalf("redirect not exercised: %v", paths)
	}
}

func downloadServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(s.Close)
	return s
}

func TestDownloadVerifiesHash(t *testing.T) {
	good := []byte("collection bytes")
	sum := sha256.Sum256(good)
	want := hex.EncodeToString(sum[:])
	dest := filepath.Join(t.TempDir(), "c.tar.gz")

	bad := downloadServer(t, []byte("wrong bytes"))
	c := &Client{HTTP: bad.Client()}
	err := c.Download(context.Background(), bad.URL, want, dest)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to name %s", err, want)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("dest exists after failed download: %v", statErr)
	}
	if m, _ := filepath.Glob(dest + "*"); len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}

	ok := downloadServer(t, good)
	c = &Client{HTTP: ok.Client()}
	if err := c.Download(context.Background(), ok.URL, want, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != string(good) {
		t.Fatalf("dest = %q", b)
	}
	// Second call skips: a server that would fail proves no request is made.
	ok.Close()
	if err := c.Download(context.Background(), ok.URL, want, dest); err != nil {
		t.Fatalf("skip failed: %v", err)
	}
}

func TestLiveGalaxy(t *testing.T) {
	if os.Getenv("SHALE_NETWORK") != "1" {
		t.Skip("set SHALE_NETWORK=1 to hit galaxy.ansible.com")
	}
	c := &Client{Server: "https://galaxy.ansible.com/api/"}
	vs, err := c.ListVersions(context.Background(), "ansible", "posix")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if v.Version == "2.2.2" {
			return
		}
	}
	t.Fatalf("2.2.2 not among %d versions", len(vs))
}

func TestTokenOnlyGoesToServerHost(t *testing.T) {
	var other []string
	body := []byte("bytes")
	sum := sha256.Sum256(body)
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = append(other, r.Header.Get("Authorization"))
		_, _ = w.Write(body)
	}))
	t.Cleanup(dl.Close)

	var same []string
	_, c := newServer(t, func(r *http.Request) { same = append(same, r.Header.Get("Authorization")) })
	c.Token = "abc"
	if _, err := c.GetVersion(context.Background(), "ansible", "posix", "2.2.2"); err != nil {
		t.Fatal(err)
	}
	// 3 requests: root discovery, 302, detail. All must carry the token.
	if len(same) != 3 {
		t.Fatalf("got %d requests, want 3", len(same))
	}
	for i, a := range same {
		if a != "Token abc" {
			t.Fatalf("request %d Authorization = %q", i, a)
		}
	}
	if err := c.Download(context.Background(), dl.URL, hex.EncodeToString(sum[:]), filepath.Join(t.TempDir(), "x.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other[0] != "" {
		t.Fatalf("other host saw Authorization %q", other)
	}
}

func TestTokenRefusedOverPlainHTTPToRemoteHost(t *testing.T) {
	c := &Client{Server: "http://galaxy.example.invalid/api/", Token: "abc"}
	_, err := c.ListVersions(context.Background(), "a", "b")
	if err == nil || !strings.Contains(err.Error(), "refusing to send") {
		t.Fatalf("err = %v", err)
	}
}

func TestRejectsBadNamesBeforeAnyRequest(t *testing.T) {
	var hits int
	_, c := newServer(t, func(*http.Request) { hits++ })
	ctx := context.Background()
	for _, bad := range [][2]string{{"..", "x"}, {"ansible", "../posix"}, {"Ansible", "posix"}, {"a/b", "c"}, {"", "x"}} {
		if _, err := c.ListVersions(ctx, bad[0], bad[1]); err == nil || !strings.Contains(err.Error(), "invalid collection name") {
			t.Errorf("ListVersions(%q, %q) err = %v", bad[0], bad[1], err)
		}
		if _, err := c.GetVersion(ctx, bad[0], bad[1], "1.0.0"); err == nil {
			t.Errorf("GetVersion(%q, %q) accepted", bad[0], bad[1])
		}
	}
	if hits != 0 {
		t.Errorf("%d requests reached the server", hits)
	}
}

func TestListVersionsStopsAtPageCap(t *testing.T) {
	old := maxPages
	maxPages = 5
	t.Cleanup(func() { maxPages = old })
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/":
			_, _ = w.Write([]byte(`{"available_versions":{"v3":"v3/"}}`))
		default:
			pages++
			fmt.Fprintf(w, `{"links":{"next":"/api/v3/collections/a/b/versions/?offset=%d"},"data":[{"version":"1.0.0"}]}`, pages)
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{Server: srv.URL + "/api/"}
	_, err := c.ListVersions(context.Background(), "a", "b")
	if err == nil || !strings.Contains(err.Error(), "more than 5 pages") {
		t.Fatalf("err = %v", err)
	}
	if pages != 5 {
		t.Errorf("fetched %d pages, want 5", pages)
	}
}

// The token goes only to the configured scheme and host, also across
// redirects, and an https to http redirect is refused.
func TestRedirectKeepsTokenOnlyOnSameServer(t *testing.T) {
	var otherAuth, sameAuth string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"available_versions":{"v3":"v3/"}}`))
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/":
			http.Redirect(w, r, "/elsewhere/", http.StatusFound)
		case "/elsewhere/":
			sameAuth = r.Header.Get("Authorization")
			http.Redirect(w, r, other.URL+"/api/", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{Server: srv.URL + "/api/", Token: "secret"}
	if _, err := c.base(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sameAuth != "Token secret" {
		t.Errorf("same-host redirect lost the token: %q", sameAuth)
	}
	if otherAuth != "" {
		t.Errorf("token leaked to another host: %q", otherAuth)
	}
}

func TestRedirectRefusesHTTPSDowngrade(t *testing.T) {
	var plainHit bool
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { plainHit = true }))
	t.Cleanup(plain.Close)
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/api/", http.StatusFound)
	}))
	t.Cleanup(tls.Close)
	c := &Client{Server: tls.URL + "/api/", Token: "secret", HTTP: tls.Client()}
	_, err := c.base(context.Background())
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("err = %v", err)
	}
	if plainHit {
		t.Error("the plain http server was contacted")
	}
}

func TestKeywordSearch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/" {
			fmt.Fprint(w, `{"available_versions":{"v3":"v3/"}}`)
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/api/v3/plugin/ansible/search/collection-versions/" || q.Get("keywords") != "posix" || q.Get("limit") != "50" || q.Get("is_highest") != "true" || r.Header.Get("Authorization") != "Token test" {
			t.Errorf("unexpected request: %v", r.URL)
		}
		fmt.Fprint(w, `{"data":[{"collection_version":{"namespace":"other","name":"roles"}},{"collection_version":{"namespace":"ansible","name":"posix"}},{"collection_version":{"namespace":"ansible","name":"posix"}},{"collection_version":{"namespace":"bad","name":"a/b"}}]}`)
	}))
	defer srv.Close()
	c := &Client{Server: srv.URL + "/api/", Token: "test"}
	names, err := c.Search(t.Context(), "posix")
	if err != nil || strings.Join(names, ",") != "ansible.posix,other.roles" {
		t.Fatalf("results: %v, %v", names, err)
	}
}
