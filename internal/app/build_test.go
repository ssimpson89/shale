package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// scriptedEngine is a fake engine.Engine: a build that succeeds, an image
// whose checks pass unless failScript matches, and an optional hook per run.
type scriptedEngine struct {
	failScript string
	failBuild  bool
	cancel     context.CancelFunc // called on the first Run, to simulate Ctrl-C
}

func (e scriptedEngine) Build(_ context.Context, _ engine.BuildRequest, out io.Writer) (string, error) {
	if e.failBuild {
		return "", errors.New("build failed")
	}
	io.WriteString(out, "#1 [1/1] FROM x\n")
	return "sha256:abc", nil
}
func (e scriptedEngine) Run(ctx context.Context, req engine.RunRequest) (*engine.RunResult, error) {
	if e.cancel != nil {
		e.cancel()
		return nil, ctx.Err()
	}
	script := req.Args[0]
	switch {
	case e.failScript != "" && strings.Contains(script, e.failScript):
		return &engine.RunResult{ExitCode: 1, Stderr: "boom"}, nil
	case strings.Contains(script, "collection list"):
		return &engine.RunResult{Stdout: `{}`}, nil
	}
	return &engine.RunResult{}, nil
}

func (scriptedEngine) Has(context.Context, string) (bool, error)  { return false, nil }
func (scriptedEngine) Save(context.Context, string, string) error { return errors.New("no images") }

func testWorkspace(t *testing.T) *Workspace {
	t.Helper()
	ws := open(t, "schema: shale/v1\nplatforms: [linux/arm64]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ntest:\n  commands: [\"git --version\"]\n")
	r, err := ws.File.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	img := func(ref string) lock.ImageLock {
		d := "sha256:" + strings.Repeat("a", 64)
		return lock.ImageLock{Ref: ref, Platforms: map[string]string{"linux/arm64": d}}
	}
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": {
		InputsHash: lock.InputsHash(r),
		Base:       img("rockylinux/rockylinux:10"),
		BaseFacts:  lock.BaseFacts{PackageManager: "dnf", Glibc: "2.39", DefaultPython: "3.12"},
		Python:     map[string]*lock.PythonLock{"linux/arm64": testPython()},
	}}}
	return ws
}

// testFiles are the Python files the test locks pin, by file name.
var testFiles = map[string]string{"ansible_core-2.20.1-py3-none-any.whl": "core", "pip-26.0.1-py3-none-any.whl": "pip"}

func testSum(body string) string { s := sha256.Sum256([]byte(body)); return hex.EncodeToString(s[:]) }

// testPython is a platform's lock with ansible-core and pip.
func testPython() *lock.PythonLock {
	pin := func(name, version, file string) lock.PythonPin {
		return lock.PythonPin{Name: name, Version: version, File: file, Hashes: []string{"sha256:" + testSum(testFiles[file])}}
	}
	return &lock.PythonLock{PythonVersion: "3.12", Wheels: []lock.PythonPin{
		pin("ansible-core", "2.20.1", "ansible_core-2.20.1-py3-none-any.whl"), pin("pip", "26.0.1", "pip-26.0.1-py3-none-any.whl"),
	}}
}

// seededCache is a cache that already holds testPython's files, so a build
// needs no index.
func seededCache(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range testFiles {
		p := pypi.CachePath(dir, testSum(body), name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// buildAll runs Build and collects what it built.
func buildAll(ctx context.Context, ws *Workspace, s Settings, o BuildOptions) ([]*BuildOutput, error) {
	var outs []*BuildOutput
	err := Build(ctx, ws, s, o, func(b *BuildOutput) { outs = append(outs, b) })
	return outs, err
}

func TestBuildReportsFailedCheckAndPassesOutputThrough(t *testing.T) {
	ws := testWorkspace(t)
	var progress strings.Builder
	s := Settings{CacheDir: seededCache(t), Driver: scriptedEngine{failScript: "git --version"}, Progress: &progress}
	outs, err := buildAll(t.Context(), ws, s, BuildOptions{Platform: "linux/arm64", Test: true})
	if err != nil || len(outs) != 1 {
		t.Fatal(outs, err)
	}
	out := outs[0]
	if !out.ChecksFailed() || out.ImageID != "sha256:abc" {
		t.Fatalf("out = %+v", out)
	}
	if last := out.Checks[len(out.Checks)-1]; last.Name != "test: git --version" || last.OK {
		t.Errorf("last check = %+v", last)
	}
	if !strings.Contains(progress.String(), "#1 [1/1] FROM x\n") {
		t.Errorf("progress = %q", progress.String())
	}
}

func TestBuildWithoutTestsRunsNone(t *testing.T) {
	ws := testWorkspace(t)
	outs, err := buildAll(t.Context(), ws, Settings{CacheDir: seededCache(t), Driver: scriptedEngine{failScript: "ansible"}}, BuildOptions{Platform: "linux/arm64"})
	if err != nil || len(outs) != 1 || len(outs[0].Checks) != 0 {
		t.Fatalf("outs = %+v, err %v", outs, err)
	}
}

func TestCancelledCheckRunIsAnError(t *testing.T) {
	ws := testWorkspace(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := Settings{CacheDir: seededCache(t), Driver: scriptedEngine{cancel: cancel}}
	_, err := buildAll(ctx, ws, s, BuildOptions{Platform: "linux/arm64", Test: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// RefreshLock rewrites a stale shale.lock, unless locked is set. Build refuses
// a stale one.
func TestRefreshLockUnlessLocked(t *testing.T) {
	ws := testWorkspace(t)
	fresh := ws.Lock.Variants["default"].InputsHash
	ws.Lock.Variants["default"].InputsHash = "stale"
	calls := 0
	s := Settings{CacheDir: seededCache(t), Driver: scriptedEngine{},
		Resolve: func(_ context.Context, _ *spec.File, old *lock.Lock, _ resolve.Options) (*lock.Lock, error) {
			calls++
			next := *old
			next.Variants = map[string]*lock.VariantLock{"default": func() *lock.VariantLock { v := *old.Variants["default"]; v.InputsHash = fresh; return &v }()}
			return &next, nil
		}}
	if _, err := buildAll(t.Context(), ws, s, BuildOptions{Platform: "linux/arm64"}); err == nil || !strings.Contains(err.Error(), "run shale check --fix") {
		t.Fatalf("build with a stale lock: %v", err)
	}
	if _, err := RefreshLock(t.Context(), ws, s, true); err == nil || !strings.Contains(err.Error(), "--locked (set by CI=true too) does not update shale.lock") || calls != 0 {
		t.Fatalf("locked: err %v, resolver calls %d", err, calls)
	}
	if res, err := RefreshLock(t.Context(), ws, s, false); err != nil || res == nil || calls != 1 {
		t.Fatalf("refresh: res %v, err %v, resolver calls %d", res, err, calls)
	}
	data, err := os.ReadFile(filepath.Join(ws.Dir, "shale.lock"))
	if err != nil || !strings.Contains(string(data), fresh) {
		t.Errorf("shale.lock not rewritten: %v", err)
	}
	if res, err := RefreshLock(t.Context(), ws, s, true); err != nil || res != nil {
		t.Errorf("fresh lock: res %v, err %v", res, err)
	}
}

func TestTag(t *testing.T) {
	ws := open(t, "schema: shale/v1\nbase: {image: x}\nansible_core: \">=2.16\"\n")
	ws.Dir = filepath.Join(t.TempDir(), "My Project")
	native := NativePlatform()
	other := map[string]string{"linux/arm64": "linux/amd64", "linux/amd64": "linux/arm64"}[native]
	_, otherArch, _ := strings.Cut(other, "/")
	rows := []struct{ image, version, flag, variant, platform, want string }{
		{"", "", "", "default", native, "localhost/shale/my-project:dev"},
		{"", "", "", "legacy", native, "localhost/shale/my-project:dev-legacy"},
		{"ghcr.io/a/b", "0.1.0", "", "default", native, "ghcr.io/a/b:0.1.0"},
		{"ghcr.io/a/b", "0.1.0", "", "legacy", native, "ghcr.io/a/b:0.1.0-legacy"},
		{"ghcr.io/a/b", "0.1.0", "", "legacy", other, "ghcr.io/a/b:0.1.0-legacy-" + otherArch},
		{"ghcr.io/a/b", "0.1.0", "v2", "default", native, "ghcr.io/a/b:v2"},
	}
	for _, r := range rows {
		ws.File.Image, ws.File.Version = r.image, r.version
		if got := Tag(ws, r.flag, r.variant, r.platform); got != r.want {
			t.Errorf("%+v: got %s", r, got)
		}
	}
}

func TestWriteBuildContextWritesContext(t *testing.T) {
	ws := open(t, "schema: shale/v1\nplatforms: [linux/arm64]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\n")
	r, err := ws.File.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	img := func(ref string) lock.ImageLock {
		d := "sha256:" + strings.Repeat("a", 64)
		return lock.ImageLock{Ref: ref, Platforms: map[string]string{"linux/arm64": d}}
	}
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": {
		InputsHash: lock.InputsHash(r),
		Base:       img("rockylinux/rockylinux:10"),
		BaseFacts:  lock.BaseFacts{PackageManager: "dnf", Glibc: "2.39", DefaultPython: "3.12"},
		Python:     map[string]*lock.PythonLock{"linux/arm64": testPython()},
	}}}
	dir, err := WriteBuildContext(t.Context(), ws, Settings{CacheDir: seededCache(t)}, "default", "linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(ws.Dir, ".shale", "build", "default", "arm64")
	if dir != want {
		t.Fatalf("dir = %s, want %s", dir, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "Containerfile")); err != nil {
		t.Fatal(err)
	}
	for name, body := range testFiles {
		if b, err := os.ReadFile(filepath.Join(dir, "python", name)); err != nil || string(b) != body {
			t.Errorf("python/%s = %q, %v", name, b, err)
		}
	}
	// A file not in the cache comes from python.index; one that is not there
	// stops the build before the engine runs.
	ws.File.Shared.Python = &spec.Python{Index: "http://127.0.0.1:1/simple"}
	if _, err := WriteBuildContext(t.Context(), ws, Settings{CacheDir: t.TempDir()}, "default", "linux/arm64"); err == nil || !strings.Contains(err.Error(), "python package ansible-core 2.20.1: ") {
		t.Errorf("empty cache, no index: err = %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(ws.Dir, ".shale", ".gitignore")); err != nil || string(b) != "*\n" {
		t.Errorf(".shale/.gitignore = %q, %v", b, err)
	}
	if _, err := WriteBuildContext(t.Context(), ws, Settings{CacheDir: seededCache(t)}, "default", "linux/amd64"); err == nil ||
		!strings.Contains(err.Error(), "linux/amd64") {
		t.Fatalf("unlisted platform: err = %v", err)
	}
}

type fakeTarSource struct{ body []byte }

func (fakeTarSource) ListVersions(context.Context, string, string) ([]galaxy.VersionSummary, error) {
	return nil, nil
}
func (fakeTarSource) GetVersion(context.Context, string, string, string) (*galaxy.VersionDetail, error) {
	return nil, nil
}
func (f fakeTarSource) Download(_ context.Context, _, _, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, f.body, 0o644)
}

func TestWriteBuildContextDownloadsAndUnpacksCollection(t *testing.T) {
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	body := "x: 1\n"
	_ = tw.WriteHeader(&tar.Header{Name: "meta/runtime.yml", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	_ = gz.Close()
	tsum := sha256.Sum256(raw.Bytes())

	ws := open(t, "schema: shale/v1\nplatforms: [linux/arm64]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ncollections: {ns.name: \"1.0.0\"}\n")
	r, _ := ws.File.Merged("default")
	d := "sha256:" + strings.Repeat("a", 64)
	img := func(ref string) lock.ImageLock {
		return lock.ImageLock{Ref: ref, Platforms: map[string]string{"linux/arm64": d}}
	}
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": {
		InputsHash: lock.InputsHash(r),
		Base:       img("rockylinux/rockylinux:10"),
		BaseFacts:  lock.BaseFacts{PackageManager: "dnf"},
		Collections: []lock.CollectionLock{{Name: "ns.name", Version: "1.0.0", Server: "galaxy",
			URL: "https://galaxy.ansible.com/api/x.tar.gz", SHA256: hex.EncodeToString(tsum[:])}},
		Python: map[string]*lock.PythonLock{"linux/arm64": testPython()},
	}}}
	s := Settings{CacheDir: seededCache(t), Galaxy: func(spec.GalaxyServer) resolve.GalaxySource { return fakeTarSource{raw.Bytes()} }}
	dir, err := WriteBuildContext(t.Context(), ws, s, "default", "linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "collections", "ns.name", "meta", "runtime.yml")); err != nil {
		t.Fatal(err)
	}
	cf, _ := os.ReadFile(filepath.Join(dir, "Containerfile"))
	if !strings.Contains(string(cf), "COPY collections/ns.name /usr/share/ansible/collections/ansible_collections/ns/name") {
		t.Fatalf("Containerfile:\n%s", cf)
	}
}

func TestEnsureShaleDirWritesGitignoreOnce(t *testing.T) {
	proj := t.TempDir()
	if err := ensureShaleDir(proj); err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(proj, ".shale", ".gitignore")
	if b, err := os.ReadFile(gi); err != nil || string(b) != "*\n" {
		t.Fatalf("gitignore = %q, %v", b, err)
	}
	// An existing file, even one the user edited, is kept.
	if err := os.WriteFile(gi, []byte("*\n!keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureShaleDir(proj); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(gi); string(b) != "*\n!keep\n" {
		t.Errorf("gitignore rewritten: %q", b)
	}
}

// Files and steps that put something under the workdir get a warning.
func TestWorkdirWarnings(t *testing.T) {
	r := resolvedDefault(t, "base: {image: x}\nansible_core: \">=2.20\"\nfiles:\n  - {content: x, dest: /runner/.ssh/config}\n  - {content: x, dest: /etc/x}\n"+
		"steps:\n  - {id: site, run: mkdir -p /runner/.local}\n  - {id: other, run: echo hi}\n")
	ws := workdirWarnings(r)
	if len(ws) != 2 || !strings.HasPrefix(ws[0], "files[0] puts /runner/.ssh/config under the workdir") || !strings.HasPrefix(ws[1], "step site writes under the workdir /runner") {
		t.Errorf("warnings = %q", ws)
	}
}
