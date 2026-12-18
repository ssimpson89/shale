package containerfile

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/spec"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fixture parses ymlFile, resolves variant, and reads the variant's lock.
func fixture(t *testing.T, ymlFile, lockFile, variant string) (*spec.Merged, *lock.VariantLock) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", ymlFile))
	if err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged(variant)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lock.Read(filepath.Join("testdata", lockFile))
	if err != nil || l == nil {
		t.Fatalf("read %s: %v", lockFile, err)
	}
	vl := l.Variants[variant]
	if vl == nil {
		t.Fatalf("%s has no variant %s", lockFile, variant)
	}
	return r, vl
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s differs from the rendered Containerfile (rerun with -update and review the diff)\n--- got ---\n%s", name, got)
	}
}

func TestRenderMinimalGolden(t *testing.T) {
	r, vl := fixture(t, "minimal.yml", "minimal.lock", "default")
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "minimal.Containerfile", got)
}

func TestRenderExampleLegacyGolden(t *testing.T) {
	r, vl := fixture(t, "example.yml", "example-legacy.lock", "legacy")
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "example-legacy-arm64.Containerfile", got)
}

func TestRenderNoCacheMountsOrLink(t *testing.T) {
	for _, c := range []struct{ yml, lock, variant string }{
		{"minimal.yml", "minimal.lock", "default"},
		{"example.yml", "example-legacy.lock", "legacy"},
	} {
		r, vl := fixture(t, c.yml, c.lock, c.variant)
		got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
		if err != nil {
			t.Fatal(err)
		}
		// Only COPY/ADD --link is banned.
		if regexp.MustCompile(`(?m)^(COPY|ADD)\s.*--link(\s|=|$)`).Match(got) {
			t.Errorf("%s: Containerfile uses COPY --link", c.variant)
		}
		for _, bad := range []string{"type=cache", "<<", "# syntax="} {
			if strings.Contains(string(got), bad) {
				t.Errorf("%s: Containerfile contains %q", c.variant, bad)
			}
		}
	}
}

func TestRenderRefreshNoneWithoutDate(t *testing.T) {
	r, vl := fixture(t, "example.yml", "example-legacy.lock", "legacy")
	vl.RefreshDate = ""
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), ": refresh=none &&") || strings.Contains(string(got), "refresh=2026") {
		t.Fatalf("expected refresh=none:\n%s", got)
	}
}

func TestContextLayoutMinimal(t *testing.T) {
	r, vl := fixture(t, "minimal.yml", "minimal.lock", "default")
	out := filepath.Join(t.TempDir(), "ctx")
	if err := WriteContext(Input{Variant: r, Lock: vl, Platform: "linux/arm64", ProjectDir: t.TempDir(), CacheDir: t.TempDir()}, out); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Containerfile", "entrypoint", "python/wheels.txt"} {
		if _, err := os.Stat(filepath.Join(out, p)); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "python", "sdists.txt")); err == nil {
		t.Error("sdists.txt must be absent when there are no sdists")
	}
	b, _ := os.ReadFile(filepath.Join(out, "python", "wheels.txt"))
	if !strings.Contains(string(b), "dumb-init==1.2.5 \\\n    --hash=sha256:") {
		t.Errorf("wheels.txt = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(out, "entrypoint")); fi.Mode().Perm()&0o100 == 0 {
		t.Error("entrypoint is not executable")
	}
}

func TestContextFilesAndRepos(t *testing.T) {
	r, vl := fixture(t, "minimal.yml", "minimal.lock", "default")
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "a.conf"), []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "x.repo"), []byte("[x]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.Def.Files = []spec.FileEntry{
		{Src: "a.conf", Dest: "/etc/a.conf", Mode: "0640"},
		{Content: "hello\n", Dest: "/etc/b.conf", Mode: "0644"},
		{Link: "/usr/bin/true", Dest: "/usr/bin/yes2", Mode: "0644"},
	}
	r.Def.System.Repos = map[string]spec.Repo{"x": {File: "x.repo"}}
	out := filepath.Join(t.TempDir(), "ctx")
	if err := WriteContext(Input{Variant: r, Lock: vl, Platform: "linux/arm64", ProjectDir: proj, CacheDir: t.TempDir()}, out); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"files/0": "A\n", "files/1": "hello\n", "repos/x.repo": "[x]\n"} {
		b, err := os.ReadFile(filepath.Join(out, p))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v", p, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "files", "2")); err == nil {
		t.Error("a link entry must not produce a file")
	}
}

func TestRenderStepsAndMicrodnf(t *testing.T) {
	r, vl := fixture(t, "example.yml", "example-legacy.lock", "legacy")
	r.Def.Steps = []spec.Step{
		{ID: "a", At: "base", Run: spec.RunList{"echo base"}},
		{ID: "b", At: "compile", Run: spec.RunList{"echo compile"}},
		{ID: "c", At: "system", Run: spec.RunList{"git lfs install --system", "echo two"}},
		{ID: "d", At: "python", Raw: []string{"ENV FROM_PYTHON=1"}},
	}
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, want := range []string{
		"/usr/bin/microdnf install -y --nodocs --setopt install_weak_deps=0 git-core sshpass",
		"RUN set -e; export PYCMD=/usr/bin/python3.11 PKGMGR=/usr/bin/microdnf; cd /; echo base\n",
		"RUN set -e; export PYCMD=/usr/bin/python3.11 PKGMGR=/usr/bin/microdnf; cd /; echo compile\n",
		"cd /; git lfs install --system; echo two\n",
		"ENV FROM_PYTHON=1\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// Order: base step, compile step in wheels, system step, python raw line.
	idx := func(sub string) int { return strings.Index(s, sub) }
	if !(idx("echo base") < idx("FROM os AS wheels") && idx("FROM os AS wheels") < idx("echo compile") &&
		idx("echo compile") < idx("FROM os AS final") && idx("FROM os AS final") < idx("git lfs install") &&
		idx("git lfs install") < idx("FROM_PYTHON")) {
		t.Errorf("steps are in the wrong stages:\n%s", s)
	}
}

// Every pip command runs the locked pip wheel against the files shale put in the
// build context, never an index; sdists build against their locked build
// requirements.
func TestRenderInstallsOffline(t *testing.T) {
	r, vl := fixture(t, "example.yml", "example-legacy.lock", "legacy")
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	pip := "/usr/bin/python3.11 /tmp/python/pip-26.0.1-py3-none-any.whl/pip "
	for _, want := range []string{
		pip + "install --no-index --no-deps --no-cache-dir --disable-pip-version-check --break-system-packages --require-hashes --find-links /tmp/python -r /tmp/python/build.txt",
		pip + "wheel --no-index --no-deps --no-cache-dir --disable-pip-version-check --no-build-isolation --require-hashes --find-links /tmp/python -r /tmp/python/sdists.txt -w /wheels",
		pip + "install --no-index --no-deps --no-cache-dir --disable-pip-version-check --break-system-packages --require-hashes --find-links /tmp/python -r /tmp/python/wheels.txt",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if n, m := strings.Count(s, " pip "), strings.Count(s, "--no-index"); n != 0 || m != 4 {
		t.Errorf("want 4 pip commands, all --no-index (got %d --no-index, %d bare pip):\n%s", m, n, s)
	}
	for _, bad := range []string{"ensurepip", "uv", "pypi.org"} {
		if strings.Contains(s, bad) {
			t.Errorf("Containerfile mentions %q:\n%s", bad, s)
		}
	}
	vl.Python["linux/arm64"].Wheels = vl.Python["linux/arm64"].Wheels[:2] // no pip
	if _, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64"}); err == nil || !strings.Contains(err.Error(), "no pip wheel") {
		t.Errorf("a lock without pip: %v", err)
	}
}

func TestRenderPullsThroughMirrors(t *testing.T) {
	r, vl := fixture(t, "example.yml", "example-legacy.lock", "legacy")
	got, err := render(Input{Variant: r, Lock: vl, Platform: "linux/arm64", Mirrors: registry.Mirrors{"docker.io": "art.corp/dockerhub", "quay.io": "art.corp/quay"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# rockylinux/rockylinux:9-minimal\nFROM art.corp/dockerhub/rockylinux/rockylinux@sha256:",
		"FROM art.corp/quay/ansible/receptor@sha256:3333",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
