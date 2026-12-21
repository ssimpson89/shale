package main

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

const fakeDockerScript = `#!/bin/sh
case "$1 $2" in
  "context inspect") echo "unix:///x/docker.sock"; exit 0 ;;
  "buildx version") echo "github.com/docker/buildx v0.30.1"; exit 0 ;;
  "version --format") echo '{"Client":{"Version":"29.10.0","Context":"colima"},"Server":{"Platform":{"Name":"Docker Engine - Community"},"Version":"29.10.0","Components":[{"Name":"Engine","Version":"29.10.0"}]}}'; exit 0 ;;
  "image inspect")
    echo sha256:feedbeef
    exit 0 ;;
  "run --rm")
    case "$*" in
      *"collection list"*) echo '{}' ;;
      *"false-test"*) echo "nope" >&2; exit 3 ;;
    esac
    exit 0 ;;
  "buildx build")
    if [ -n "$FAIL_TAG" ]; then case "$*" in *"$FAIL_TAG "*) echo "RUN failed" >&2; exit 1 ;; esac; fi
    echo "args: $*" >&2
    echo '#1 [1/2] FROM busybox' >&2
    echo '#2 [2/2] RUN echo hi' >&2
    exit 0 ;;
esac
echo "unexpected: $*" >&2
exit 1
`

// buildEnv isolates the environment and puts a fake docker on PATH.
func buildEnv(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fakeDockerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	seedPythonCache(t)
	for _, k := range []string{"SHALE_ENGINE", "DOCKER_HOST", "CONTAINER_HOST", "FAIL_TAG"} {
		t.Setenv(k, "")
	}
}

func TestBuildPrintsEngineLineAndPassesBuildOutputThrough(t *testing.T) {
	buildEnv(t)
	dir := lockedProject(t)
	code, out, errs := exec(t, "--dir", dir, "build")
	if code != exitOK {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	lines := strings.Split(strings.TrimRight(errs, "\n"), "\n")
	if lines[0] != "engine: docker 29.10.0 (context colima, buildx ok, picked automatically)" {
		t.Errorf("first line = %q", lines[0])
	}
	if !strings.Contains(errs, "#1 [1/2] FROM busybox\n") || !strings.Contains(errs, "#2 [2/2] RUN echo hi\n") {
		t.Errorf("stderr = %q", errs)
	}
	arch := strings.TrimPrefix(app.NativePlatform(), "linux/")
	tag := "localhost/shale/" + strings.ToLower(filepath.Base(dir)) + ":dev"
	if !strings.Contains(out, "built "+tag+" (sha256:feedbeef)") || !strings.Contains(errs, "shale.yml has no image:, so images are named localhost/shale/") {
		t.Errorf("stdout = %q, want tag %s", out, tag)
	}
	if _, err := os.Stat(filepath.Join(dir, ".shale", "build", "default", arch, "Containerfile")); err != nil {
		t.Errorf("the Containerfile is not left under .shale/build: %v", err)
	}
}

func TestBuildRunsChecksUnlessNoCheck(t *testing.T) {
	buildEnv(t)
	dir := lockedProject(t)
	code, out, errs := exec(t, "--dir", dir, "build")
	if code != exitOK {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	for _, want := range []string{"ok    ansible runs\n", "ok    ansible-runner runs\n", "ok    python imports\n", "ok    collections\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q: %q", want, out)
		}
	}
	code, out, errs = exec(t, "--dir", dir, "build", "--no-test")
	if code != exitOK || !strings.Contains(out, "built ") || strings.Contains(out, "ok    ") {
		t.Errorf("--no-test: code %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestBuildFailingCheckExitsOne(t *testing.T) {
	buildEnv(t)
	yml := "schema: shale/v1\nplatforms: [" + app.NativePlatform() + "]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ntest:\n  commands: [false-test]\n"
	dir := lockedProjectYML(t, yml)
	code, out, errs := exec(t, "--dir", dir, "build")
	if code != exitFailed || !strings.Contains(out, "fail  test: false-test: exit 3: nope\n") || !strings.Contains(errs, "error: image tests failed") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	if code, _, _ = exec(t, "--dir", dir, "build", "--no-test"); code != exitOK {
		t.Errorf("--no-test should skip the failing command, code %d", code)
	}
}

func TestBuildLockedFailsWhenLockIsOld(t *testing.T) {
	buildEnv(t)
	dir := lockedProject(t)
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte("schema: shale/v1\nplatforms: ["+app.NativePlatform()+"]\nbase: {image: rockylinux/rockylinux:9}\nansible_core: \">=2.20\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := exec(t, "--dir", dir, "build", "--locked")
	if code != exitFailed || !strings.Contains(errs, "error: shale.lock does not match shale.yml for variant default (shale.yml changed since shale.lock was written). --locked (set by CI=true too) does not update shale.lock: run shale check --fix, then commit shale.lock.\n") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(errs, "engine:") {
		t.Errorf("the engine was probed before the lock was checked: %q", errs)
	}
	t.Setenv("CI", "true")
	if code, _, errs = exec(t, "--dir", dir, "build"); code != exitFailed || !strings.Contains(errs, "--locked (set by CI=true too)") {
		t.Fatalf("CI=true: code %d, stderr %q", code, errs)
	}
}

func TestBuildRefreshesOldLock(t *testing.T) {
	buildEnv(t)
	f := useFakes(t)
	settingsHook0 := settingsHook
	settingsHook = func(s *app.Settings) { settingsHook0(s); s.Driver = nil } // use the fake docker
	dir := lockedProject(t)
	yml := "schema: shale/v1\nplatforms: [" + app.NativePlatform() + "]\nbase: {image: rockylinux/rockylinux:9}\nansible_core: \">=2.20\"\n"
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := exec(t, "--dir", dir, "build")
	if code != exitOK || strings.Join(f.touched, ",") != "resolve" || !strings.HasPrefix(out, "shale.lock was out of date:\n") || !strings.Contains(out, "Wrote shale.lock.\n") {
		t.Fatalf("code %d, touched %v, stdout %q, stderr %q", code, f.touched, out, errs)
	}
	l, err := lock.Read(filepath.Join(dir, "shale.lock"))
	if err != nil || l.Variants["default"].Base.Ref != "rockylinux/rockylinux:9" {
		t.Errorf("shale.lock not refreshed: %v %+v", err, l)
	}
}

func TestBuildEngineProblems(t *testing.T) {
	buildEnv(t)
	dir := lockedProject(t)
	code, _, errs := exec(t, "--dir", dir, "build", "--engine", "rkt")
	if code != exitFailed || !strings.Contains(errs, `error: unknown engine "rkt"`) {
		t.Errorf("unsupported engine: code %d, stderr %q", code, errs)
	}

	t.Setenv("SHALE_ENGINE", "podman")
	code, _, errs = exec(t, "--dir", dir, "build")
	if code != exitFailed || !strings.Contains(errs, "error: podman not found on PATH") {
		t.Errorf("SHALE_ENGINE: code %d, stderr %q", code, errs)
	}
	_, _, errs = exec(t, "--dir", dir, "build", "--engine", "docker")
	if !strings.HasPrefix(errs, "engine: docker 29.10.0 (context colima, buildx ok, picked by --engine)") {
		t.Errorf("--engine beats SHALE_ENGINE: stderr %q", errs)
	}

	t.Setenv("SHALE_ENGINE", "")
	t.Setenv("PATH", t.TempDir())
	code, _, errs = exec(t, "--dir", dir, "build")
	if code != exitFailed || !strings.Contains(errs, "error: no usable container engine found") || !strings.Contains(errs, "override: --engine") {
		t.Errorf("no engine: code %d, stderr %q", code, errs)
	}
}

// built lists the tags in "built <tag> (...)" lines.
func built(out string) []string {
	var tags []string
	for _, l := range strings.Split(out, "\n") {
		if t, ok := strings.CutPrefix(l, "built "); ok {
			t, _, _ = strings.Cut(t, " ")
			tags = append(tags, t)
		}
	}
	return tags
}

func TestBuildVariants(t *testing.T) {
	buildEnv(t)
	dir := lockedProjectYML(t, "image: example.com/ee\n"+twoVariantYML())
	// No name: every variant.
	code, out, errs := exec(t, "--dir", dir, "build", "--locked")
	if got := strings.Join(built(out), " "); code != exitOK || got != "example.com/ee:dev example.com/ee:dev-legacy" {
		t.Fatalf("all: code %d, built %q, stderr %q", code, got, errs)
	}
	if !strings.Contains(errs, "building legacy for "+app.NativePlatform()+"\n") {
		t.Errorf("no building line: %q", errs)
	}
	// Names pick those variants.
	code, out, errs = exec(t, "--dir", dir, "build", "legacy")
	if got := strings.Join(built(out), " "); code != exitOK || got != "example.com/ee:dev-legacy" {
		t.Fatalf("named: code %d, built %q, stderr %q", code, got, errs)
	}
	code, out, _ = exec(t, "--dir", dir, "build", "legacy", "default")
	if got := strings.Join(built(out), " "); code != exitOK || got != "example.com/ee:dev-legacy example.com/ee:dev" {
		t.Fatalf("two named: code %d, built %q", code, got)
	}
	if code, _, errs = exec(t, "--dir", dir, "build", "nope"); code != exitUsage || !strings.Contains(errs, `unknown variant "nope" (variants: default, legacy)`) {
		t.Errorf("unknown: code %d, stderr %q", code, errs)
	}
}

func TestBuildTagsAndLabels(t *testing.T) {
	buildEnv(t)
	native := app.NativePlatform()
	other := map[string]string{"linux/arm64": "linux/amd64", "linux/amd64": "linux/arm64"}[native]
	dir := lockedProjectYML(t, "schema: shale/v1\nimage: ghcr.io/example/my-ee\nversion: 1.2.0\nplatforms: [linux/amd64, linux/arm64]\n"+
		"base: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\n")
	// Plain build: this machine's platform only, then the command for the other.
	code, out, errs := exec(t, "--dir", dir, "build", "--no-test")
	if got := strings.Join(built(out), " "); code != exitOK || got != "ghcr.io/example/my-ee:1.2.0" {
		t.Fatalf("code %d, built %q, stderr %q", code, got, errs)
	}
	if !strings.Contains(out, "skipped "+other+", which is not this machine's platform: build it with\n  shale build --platform "+other+"\n") {
		t.Errorf("no skipped line: %q", out)
	}
	// --platform builds that one, emulated.
	code, out, errs = exec(t, "--dir", dir, "build", "--no-test", "--platform", other)
	if got := strings.Join(built(out), " "); code != exitOK || got != "ghcr.io/example/my-ee:1.2.0-"+strings.TrimPrefix(other, "linux/") {
		t.Fatalf("--platform: code %d, built %q, stderr %q", code, got, errs)
	}
	if strings.Contains(out, "skipped") {
		t.Errorf("explicit --platform reported unrelated platforms: %q", out)
	}
	if !strings.Contains(errs, "building default for "+other+" (emulated on this ") {
		t.Errorf("no emulation note: %q", errs)
	}
	for _, l := range []string{"org.opencontainers.image.version=1.2.0", "org.opencontainers.image.created=2026-01-02T00:00:00Z", "org.opencontainers.image.vendor= ", "shale.lock.sha256=",
		"shale.ansible-core=2.20.1", "shale.variant=default", "org.opencontainers.image.base.name=rockylinux/rockylinux:10",
		"org.opencontainers.image.base.digest=sha256:aaaa"} {
		if !strings.Contains(errs, "--label "+l) {
			t.Errorf("label %s missing: %q", l, errs)
		}
	}
	if !strings.Contains(errs, "--label org.opencontainers.image.revision= ") {
		t.Errorf("revision label outside a git repository: %q", errs)
	}

	code, out, errs = exec(t, "--dir", dir, "build", "--no-test", "--platform", native, "--version", "1.2.1-rc1")
	if got := strings.Join(built(out), " "); code != exitOK || got != "ghcr.io/example/my-ee:1.2.1-rc1" || !strings.Contains(errs, "image.version=1.2.1-rc1") {
		t.Fatalf("--version: code %d, built %q, stderr %q", code, got, errs)
	}
	if code, _, errs = exec(t, "--dir", dir, "build", "--version", "v/1"); code != exitUsage || !strings.Contains(errs, "not a valid image tag") {
		t.Errorf("bad --version: code %d, stderr %q", code, errs)
	}
}

// A failed build says which variant and platform, stops, and with several
// variants ends with what was built, what failed and what did not run.
func TestBuildFailureSummary(t *testing.T) {
	buildEnv(t)
	yml := "image: example.com/ee\n" + strings.Replace(twoVariantYML(), "legacy: {}", "legacy: {}\n  third: {}", 1)
	dir := lockedProjectYML(t, yml)
	t.Setenv("FAIL_TAG", "example.com/ee:dev-legacy")
	code, out, errs := exec(t, "--dir", dir, "build", "--no-test")
	want := "summary for " + app.NativePlatform() + ":\n  built         default\n  failed        legacy\n  not run       third\nretry: shale build legacy third\n"
	if code != exitFailed || !strings.Contains(out, want) {
		t.Fatalf("code %d, out %q", code, out)
	}
	if !strings.Contains(errs, "error: legacy "+app.NativePlatform()+": docker build failed: exit status 1\n") {
		t.Errorf("stderr %q", errs)
	}
}

// Failed image tests do not stop the run: the next variants still build, the
// summary lists the failure and the retry command, and shale build exits 1.
func TestBuildTestFailureKeepsGoing(t *testing.T) {
	buildEnv(t)
	yml := "image: example.com/ee\n" + strings.Replace(twoVariantYML(), "default: {}", "default:\n    test: {commands: [false-test]}", 1)
	dir := lockedProjectYML(t, yml)
	code, out, errs := exec(t, "--dir", dir, "build")
	want := "summary for " + app.NativePlatform() + ":\n  tests failed  default\n  built         legacy\nretry: shale build default\n"
	if code != exitFailed || !strings.Contains(out, want) || !strings.Contains(out, "built example.com/ee:dev-legacy") {
		t.Fatalf("code %d, out %q, err %q", code, out, errs)
	}
	if !strings.Contains(errs, "error: image tests failed") {
		t.Errorf("stderr %q", errs)
	}
}

// When platforms: does not list this machine's platform, plain shale build
// fails before resolving or writing anything, including in CI.
func TestBuildOnlyListedPlatforms(t *testing.T) {
	buildEnv(t)
	other := map[string]string{"linux/arm64": "linux/amd64", "linux/amd64": "linux/arm64"}[app.NativePlatform()]
	dir := lockedProjectYML(t, "schema: shale/v1\nplatforms: ["+other+"]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\n")
	for _, ci := range []string{"", "true"} {
		t.Setenv("CI", ci)
		code, out, errs := exec(t, "--dir", dir, "build")
		if code != exitFailed || out != "" || !strings.Contains(errs, "nothing was built") || !strings.Contains(errs, "shale build --platform "+other) {
			t.Fatalf("CI=%q: code %d, out %q, err %q", ci, code, out, errs)
		}
	}
	if code, _, errs := exec(t, "--dir", dir, "build", "--platform", app.NativePlatform()); code != exitUsage || !strings.Contains(errs, "is not in platforms:") {
		t.Errorf("code %d, stderr %q", code, errs)
	}
}

func TestBuildRevisionIsDirtyWithUncommittedFiles(t *testing.T) {
	gitPath, err := osexec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	buildEnv(t)
	// Link only git onto PATH: adding git's directory (often /usr/bin) would
	// also expose a real podman or buildah and bypass the fake docker.
	gitBin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(gitBin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+gitBin)
	dir := lockedProject(t)
	git := func(args ...string) string {
		out, err := osexec.Command(gitPath, append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	head := git("rev-parse", "HEAD")
	if _, _, errs := exec(t, "--dir", dir, "build", "--no-test"); !strings.Contains(errs, "--label org.opencontainers.image.revision="+head+" ") {
		t.Errorf("clean: %q", errs)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, errs := exec(t, "--dir", dir, "build", "--no-test"); !strings.Contains(errs, "--label org.opencontainers.image.revision="+head+"-dirty ") {
		t.Errorf("dirty: %q", errs)
	}
}
