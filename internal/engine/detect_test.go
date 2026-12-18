package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakes puts copies of the named testdata scripts on PATH as docker and
// podman, and returns the directory.
func fakes(t *testing.T, docker, podman string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range map[string]string{"docker": docker, "podman": podman} {
		if src == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join("testdata", src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

func byName(t *testing.T, sts []Status, name string) Status {
	t.Helper()
	for _, s := range sts {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no status for %s in %+v", name, sts)
	return Status{}
}

func TestDetectPrefersDocker(t *testing.T) {
	fakes(t, "docker-ok", "podman-local")
	e, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err != nil {
		t.Fatal(err)
	}
	if engineName(e) != "docker" {
		t.Errorf("chosen = %s, want docker", engineName(e))
	}
	d := byName(t, sts, "docker")
	if d.State != "usable" || !d.Chosen || d.Version != "29.10.0" || d.Source != "auto" {
		t.Errorf("docker status = %+v", d)
	}
	if !strings.Contains(d.Detail, "context colima") || !strings.Contains(d.Detail, "buildx ok") {
		t.Errorf("docker detail = %q", d.Detail)
	}
	if p := byName(t, sts, "podman"); p.Chosen || p.State != "usable" {
		t.Errorf("podman status = %+v", p)
	}
}

func TestDetectDockerIsPodman(t *testing.T) {
	fakes(t, "docker-podman", "")
	e, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err == nil {
		t.Fatalf("Detect chose %s, want an error", engineName(e))
	}
	d := byName(t, sts, "docker")
	want := "the docker context podmanctx points at podman; use --engine podman"
	if d.State != "unusable" || d.Detail != want {
		t.Errorf("docker status = %+v, want unusable with %q", d, want)
	}
}

func TestDetectDockerStoppedAndNoBuildx(t *testing.T) {
	fakes(t, "docker-stopped", "")
	_, sts, _ := DetectEnv(context.Background(), "auto", "auto", Env{})
	d := byName(t, sts, "docker")
	if d.State != "stopped" || d.Detail != "daemon not answering (context colima)" {
		t.Errorf("stopped status = %+v", d)
	}
	fakes(t, "docker-nobuildx", "")
	_, sts, _ = DetectEnv(context.Background(), "auto", "auto", Env{})
	d = byName(t, sts, "docker")
	if d.State != "unusable" || d.Detail != "buildx missing" {
		t.Errorf("nobuildx status = %+v", d)
	}
}

func TestDetectRemotePodmanSkipped(t *testing.T) {
	fakes(t, "", "podman-remote")
	log := filepath.Join(t.TempDir(), "contact.log")
	t.Setenv("PODMAN_CONTACT_LOG", log)
	start := time.Now()
	_, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err == nil {
		t.Fatal("want an error when nothing is usable")
	}
	p := byName(t, sts, "podman")
	if p.State != "skipped" || p.Detail != "default connection lab is remote" {
		t.Errorf("podman status = %+v", p)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("the remote podman connection was contacted under auto")
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("skipping took %s", time.Since(start))
	}
}

func TestDetectExplicitUnusable(t *testing.T) {
	fakes(t, "docker-stopped", "podman-local")
	e, sts, err := DetectEnv(context.Background(), "docker", "flag", Env{})
	if err == nil {
		t.Fatalf("Detect chose %s, want an error", engineName(e))
	}
	if err.Error() != "daemon not answering (context colima)" {
		t.Errorf("error = %q", err)
	}
	if len(sts) != 1 || sts[0].Name != "docker" || sts[0].Source != "flag" {
		t.Errorf("statuses = %+v, want only docker, source flag", sts)
	}
}

func TestDetectExplicitRemotePodmanIsProbed(t *testing.T) {
	fakes(t, "", "podman-local")
	e, sts, err := DetectEnv(context.Background(), "podman", "env", Env{})
	if err != nil {
		t.Fatal(err)
	}
	if engineName(e) != "podman" || sts[0].Version != "5.4.1" || sts[0].Source != "env" {
		t.Errorf("chosen %s, statuses %+v", engineName(e), sts)
	}
}

func TestDetectUnknownSetting(t *testing.T) {
	fakes(t, "docker-ok", "")
	_, _, err := DetectEnv(context.Background(), "rkt", "flag", Env{})
	if err == nil || !strings.Contains(err.Error(), `unknown engine "rkt"`) {
		t.Errorf("error = %v", err)
	}
}

func TestNothingUsableMessage(t *testing.T) {
	onOS(t, "darwin") // the message is per OS; Linux adds buildah
	fakes(t, "", "")
	_, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err == nil {
		t.Fatal("want an error")
	}
	want := "no usable container engine found (looked for docker and podman)\n" +
		"  docker:   start Docker Desktop, colima or OrbStack, or install Docker with buildx\n" +
		"  podman:   install podman; on macOS also run: podman machine start\n" +
		"  override: --engine docker or --engine podman, or set SHALE_ENGINE"
	if err.Error() != want {
		t.Errorf("error =\n%s\nwant\n%s", err, want)
	}
	if d := byName(t, sts, "docker"); d.State != "missing" {
		t.Errorf("docker status = %+v", d)
	}
}

func TestProbeTimesOut(t *testing.T) {
	fakes(t, "docker-hang", "")
	start := time.Now()
	_, sts, err := DetectEnv(context.Background(), "docker", "flag", Env{})
	if err == nil {
		t.Fatal("want an error")
	}
	if el := time.Since(start); el > 6*time.Second {
		t.Errorf("Detect took %s, want under 6s", el)
	}
	if d := byName(t, sts, "docker"); !strings.Contains(d.Detail, "no answer in 5s") {
		t.Errorf("detail = %q", d.Detail)
	}
}

func TestNewBinaryOverride(t *testing.T) {
	e, err := newDriver("docker", filepath.Join("testdata", "docker-ok"))
	if err != nil {
		t.Fatal(err)
	}
	if st := e.probe(context.Background(), false, Env{}); st.State != "usable" {
		t.Errorf("status = %+v", st)
	}
	if _, err := newDriver("rkt", ""); err == nil {
		t.Error("newDriver(rkt) should fail")
	}
}

// TestAutoNeverContactsWhenLocalityUnknown checks that under auto an engine
// whose locality cannot be established, or is remote, is skipped and the
// fake logs no contact.
func TestAutoNeverContactsWhenLocalityUnknown(t *testing.T) {
	cases := []struct {
		name, docker, podman string
		env                  Env
		engine, detail       string
	}{
		{"docker tcp context", "docker-remote", "", Env{}, "docker", "is remote"},
		{"docker context inspect fails", "docker-ctxfail", "", Env{}, "docker", "could not tell"},
		{"DOCKER_HOST ssh", "docker-logging", "", Env{DockerHost: "ssh://u@192.0.2.9"}, "docker", "is remote"},
		{"DOCKER_HOST tcp", "docker-logging", "", Env{DockerHost: "tcp://192.0.2.9:2375"}, "docker", "is remote"},
		{"podman connection list fails", "", "podman-connfail", Env{}, "podman", "could not read podman connections"},
		{"podman bad JSON", "", "podman-badjson", Env{}, "podman", "could not read podman connections"},
		{"podman no default", "", "podman-nodefault", Env{}, "podman", "none is the default"},
		{"CONTAINER_HOST set", "", "podman-empty", Env{ContainerHost: "ssh://u@192.0.2.9/run/podman.sock"}, "podman", "CONTAINER_HOST"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakes(t, c.docker, c.podman)
			log := filepath.Join(t.TempDir(), "contact.log")
			t.Setenv("CONTACT_LOG", log)
			start := time.Now()
			_, sts, err := DetectEnv(context.Background(), "auto", "auto", c.env)
			if err == nil {
				t.Fatal("want an error: nothing is usable")
			}
			st := byName(t, sts, c.engine)
			if st.State != StateSkipped || !strings.Contains(st.Detail, c.detail) {
				t.Errorf("status = %+v, want skipped containing %q", st, c.detail)
			}
			if _, err := os.Stat(log); err == nil {
				data, _ := os.ReadFile(log)
				t.Errorf("engine was contacted: %s", data)
			}
			if time.Since(start) > 3*time.Second {
				t.Errorf("took %s", time.Since(start))
			}
		})
	}
}

func TestPodmanEmptyConnectionListProbesLocal(t *testing.T) {
	// No connections at all is a plain local install: plain `podman info` is
	// allowed (here the fake logs it and hangs, so it must time out as
	// unusable rather than be skipped).
	fakes(t, "", "podman-empty")
	t.Setenv("CONTACT_LOG", filepath.Join(t.TempDir(), "c.log"))
	e, _ := newDriver("podman", "")
	st := e.probe(context.Background(), true, Env{})
	if st.State == StateSkipped {
		t.Errorf("status = %+v, want a real probe", st)
	}
}

// engineName says which driver Detect returned.
func engineName(e Engine) string {
	switch e.(type) {
	case *dockerEngine:
		return "docker"
	case *podmanEngine:
		return "podman"
	case *buildahEngine:
		return "buildah"
	}
	return "?"
}
