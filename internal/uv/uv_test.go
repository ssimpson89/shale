package uv

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
)

func TestParseCompiledFixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/uv/compile-output.txt")
	if err != nil {
		t.Fatal(err)
	}
	pins, err := ParseCompiled(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 81 {
		t.Fatalf("got %d pins, want 81", len(pins))
	}
	by := map[string]lock.PythonPin{}
	for _, p := range pins {
		by[p.Name] = p
	}
	a := by["aiohappyeyeballs"]
	if a.Version != "2.7.1" || len(a.Hashes) != 2 || !slices.Equal(a.Via, []string{"aiohttp"}) {
		t.Fatalf("aiohappyeyeballs = %+v", a)
	}
	if !strings.HasPrefix(a.Hashes[0], "sha256:065665c0") {
		t.Fatalf("hash = %q", a.Hashes[0])
	}
	if got := by["attrs"].Via; !slices.Equal(got, []string{"aiohttp", "jsonschema", "referencing"}) {
		t.Fatalf("attrs via = %v", got)
	}
}

func TestParseCompiledRejectsGarbage(t *testing.T) {
	if _, err := ParseCompiled("not a pin line\n"); err == nil {
		t.Fatal("expected error")
	}
}

func fakeTarGz(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"uv-x/uvx", "other"}, {"uv-x/uv", body}} {
		tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body))})
		tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestEnsureRejectsBadChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(fakeTarGz(t, "evil"))
	}))
	defer srv.Close()
	old := downloadBase
	downloadBase = srv.URL
	defer func() { downloadBase = old }()
	cache := t.TempDir()
	_, err := Ensure(context.Background(), cache, "")
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want checksum error", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "uv", Version, "uv")); err == nil {
		t.Fatal("binary extracted despite bad checksum")
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	p := filepath.Join(t.TempDir(), "uv")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnsureOverrideVersionMismatch(t *testing.T) {
	p := writeScript(t, "echo 'uv 0.12.0'\n")
	_, err := Ensure(context.Background(), t.TempDir(), p)
	want := "SHALE_UV points at uv 0.12.0; shale needs uv " + Version
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestEnsureOverrideAccepted(t *testing.T) {
	p := writeScript(t, "echo 'uv "+Version+" (abc 2026-01-01)'\n")
	got, err := Ensure(context.Background(), t.TempDir(), p)
	if err != nil || got != p {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCompileArgs(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "rec.txt")
	p := writeScript(t, `{
  echo "PWD=$PWD"
  echo "UV_NO_CONFIG=$UV_NO_CONFIG"
  echo "ENV<<"; env; echo ">>ENV"
  echo "ARGS=$*"
  echo "IN<<"; cat requirements.in
  echo "PREV<<"; cat requirements.txt
} > `+rec+`
printf 'requests==2.0.0 \\\n    --hash=sha256:aa\n    # via -r requirements.in\n' > requirements.txt
`)
	caller, _ := os.Getwd()
	t.Setenv("UV_EXTRA_INDEX_URL", "https://evil.example/simple")
	t.Setenv("UV_EXCLUDE_NEWER", "2001-01-01")
	t.Setenv("VIRTUAL_ENV", "/hostile/venv")
	t.Setenv("PIP_INDEX_URL", "https://evil.example/pip")
	t.Setenv("PYTHONPATH", "/hostile/py")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	t.Setenv("UV_SYSTEM_CERTS", "1")
	t.Setenv("UV_HTTP_TIMEOUT", "120")
	t.Setenv("UV_INDEX_SHALE_PASSWORD", "from-the-caller")
	pins, err := Compile(context.Background(), CompileRequest{
		Binary: p, PythonVersion: "3.12", PythonPlatform: "aarch64-manylinux_2_39",
		Index: "https://pypi.example/simple", Token: "alice:s3cret", CacheDir: "/cache/uv",
		Requirements: []lock.Requirement{{Line: "requests>=2", Source: "shale.yml"}},
		Previous:     []lock.PythonPin{{Name: "requests", Version: "1.9.0"}},
		Upgrade:      []string{"requests", "idna"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) != 1 || pins[0].Name != "requests" || pins[0].Version != "2.0.0" {
		t.Fatalf("pins = %+v", pins)
	}
	b, _ := os.ReadFile(rec)
	out := string(b)
	for _, want := range []string{
		"UV_NO_CONFIG=1",
		"pip compile requirements.in -o requirements.txt --python-version 3.12 --python-platform aarch64-manylinux_2_39",
		"--generate-hashes", "--no-header", "--default-index shale=https://pypi.example/simple", "--cache-dir /cache/uv",
		"--no-managed-python", "--no-python-downloads", "--no-progress",
		"--upgrade-package requests --upgrade-package idna",
		"requests>=2  # shale.yml", "requests==1.9.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"UV_EXTRA_INDEX_URL=", "UV_EXCLUDE_NEWER=", "VIRTUAL_ENV=", "PIP_INDEX_URL=", "PYTHONPATH="} {
		if strings.Contains(out, "\n"+bad) {
			t.Errorf("hostile %s reached uv", bad)
		}
	}
	for _, want := range []string{"HTTPS_PROXY=http://proxy.example:3128", "UV_SYSTEM_CERTS=1", "UV_HTTP_TIMEOUT=120", "UV_INDEX_SHALE_USERNAME=alice", "UV_INDEX_SHALE_PASSWORD=s3cret"} {
		if !strings.Contains(out, "\n"+want+"\n") {
			t.Errorf("%s not passed:\n%s", want, out)
		}
	}
	if strings.Contains(out, "from-the-caller") || strings.Contains(out, "ARGS=") && strings.Contains(out[strings.Index(out, "ARGS="):], "s3cret") {
		t.Errorf("the token is on the command line or the caller's UV_INDEX_SHALE_PASSWORD got through:\n%s", out)
	}
	if strings.Contains(out, "PWD="+caller+"\n") {
		t.Errorf("ran in caller dir %s", caller)
	}
	if strings.Contains(out, " --upgrade ") {
		t.Errorf("unexpected --upgrade:\n%s", out)
	}
}

func TestCompileUpgradeAll(t *testing.T) {
	rec := filepath.Join(t.TempDir(), "rec.txt")
	p := writeScript(t, `echo "$*" > `+rec+"\n: > requirements.txt\n")
	_, err := Compile(context.Background(), CompileRequest{Binary: p, Upgrade: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(rec)
	if !strings.HasSuffix(strings.TrimSpace(string(b)), "--upgrade") || strings.Contains(string(b), "--upgrade-package") {
		t.Fatalf("args = %s", b)
	}
}

func TestCompileFailureReturnsStderr(t *testing.T) {
	p := writeScript(t, "echo 'No solution found: nosuchpkg' >&2\nexit 2\n")
	_, err := Compile(context.Background(), CompileRequest{Binary: p})
	if err == nil || !strings.Contains(err.Error(), "No solution found: nosuchpkg") {
		t.Fatalf("err = %v", err)
	}
}

func TestLiveCompile(t *testing.T) {
	if os.Getenv("SHALE_NETWORK") != "1" {
		t.Skip("set SHALE_NETWORK=1")
	}
	cache := t.TempDir()
	ctx := context.Background()
	bin, err := Ensure(ctx, cache, "")
	if err != nil {
		t.Fatal(err)
	}
	pins, err := Compile(ctx, CompileRequest{
		Binary: bin, PythonVersion: "3.12", PythonPlatform: "aarch64-manylinux_2_39",
		Index: "https://pypi.org/simple", CacheDir: filepath.Join(cache, "uv-cache"),
		Requirements: []lock.Requirement{{Line: "ansible-core>=2.20,<2.21", Source: "shale.yml"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pins {
		if p.Name == "ansible-core" && strings.HasPrefix(p.Version, "2.20.") && len(p.Hashes) > 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("ansible-core 2.20.x not in %d pins", len(pins))
	}
}

func TestPreviewDoesNotRetryWithBuilds(t *testing.T) {
	binary := writeScript(t, `case " $* " in
  *" --no-build "*) echo 'sdistonly has no wheels' >&2; exit 1 ;;
  *) : > requirements.txt ;;
esac`)
	req := CompileRequest{Binary: binary, PreviewOnly: true}
	_, err := Compile(t.Context(), req)
	if err == nil || !strings.Contains(err.Error(), "MCP preview disables Python source builds") || !strings.Contains(err.Error(), "sdistonly has no wheels") {
		t.Fatalf("preview failure: %v", err)
	}
	req.PreviewOnly = false
	if _, err := Compile(t.Context(), req); err != nil {
		t.Fatalf("normal compilation: %v", err)
	}
}
