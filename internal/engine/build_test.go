package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeBin writes an executable shell script and returns its path.
func fakeBin(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// recorder is a fake engine that writes its arguments, one per line, to a
// file, answers image inspect, and prints a build line.
func recorder(t *testing.T, name string) (bin, argvFile string) {
	t.Helper()
	argvFile = filepath.Join(t.TempDir(), "argv")
	body := `case "$*" in
  *"image inspect"*) echo sha256:abc123; exit 0 ;;
esac
for a in "$@"; do printf '%s\n' "$a" >> ` + argvFile + `; done
echo '[1/1] STEP 1/1: FROM scratch'
echo '[1/1] COMMIT x'
`
	return fakeBin(t, name, body), argvFile
}

func readArgv(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func equal(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }

func TestBuildArgsDocker(t *testing.T) {
	bin, argv := recorder(t, "docker")
	e := &dockerEngine{binary: bin}
	id, err := e.Build(context.Background(), BuildRequest{
		ContextDir: "/ctx", Containerfile: "/ctx/Containerfile", Tag: "localhost/shale/x:default-arm64",
		Platform: "linux/arm64",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"buildx", "build", "--progress=plain", "--provenance=false", "--sbom=false", "--load",
		"--platform", "linux/arm64", "-f", "/ctx/Containerfile", "-t", "localhost/shale/x:default-arm64",
		"/ctx"}
	if got := readArgv(t, argv); !equal(got, want) {
		t.Errorf("argv = %q\nwant   %q", got, want)
	}
	if id != "sha256:abc123" {
		t.Errorf("image id = %q", id)
	}
}

func TestBuildArgsPodman(t *testing.T) {
	req := BuildRequest{ContextDir: "/ctx", Containerfile: "/ctx/Containerfile", Tag: "localhost/shale/x:default-amd64", Platform: "linux/amd64"}
	tail := []string{"build", "--layers", "--format", "oci", "--security-opt", "label=disable", "--platform", "linux/amd64",
		"-f", "/ctx/Containerfile", "-t", "localhost/shale/x:default-amd64", "/ctx"}

	bin, argv := recorder(t, "podman")
	e := &podmanEngine{binary: bin, connection: "machine"}
	id, err := e.Build(context.Background(), req, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readArgv(t, argv), append([]string{"--connection", "machine"}, tail...); !equal(got, want) {
		t.Errorf("argv = %q\nwant   %q", got, want)
	}
	if id != "sha256:abc123" {
		t.Errorf("image id = %q", id)
	}

	bin, argv = recorder(t, "podman")
	if _, err := (&podmanEngine{binary: bin}).Build(context.Background(), req, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readArgv(t, argv); !equal(got, tail) {
		t.Errorf("no-connection argv = %q\nwant %q", got, tail)
	}
}

func TestDetectSetsPodmanConnection(t *testing.T) {
	fakes(t, "", "podman-local")
	e, _, err := DetectEnv(context.Background(), "podman", "flag", Env{})
	if err != nil {
		t.Fatal(err)
	}
	if c := e.(*podmanEngine).connection; c != "machine" {
		t.Errorf("connection = %q, want machine", c)
	}
}

func TestRunArgs(t *testing.T) {
	bin, argv := recorder(t, "podman")
	e := &podmanEngine{binary: bin, connection: "machine"}
	res, err := e.Run(context.Background(), RunRequest{
		Image: "img", Entrypoint: []string{"sh", "-c"}, Args: []string{"id"}, User: "1000",
		Mounts: []Mount{{Src: "/a", Dst: "/b", ReadOnly: true}, {Src: "/c", Dst: "/d"}},
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("run = %+v, %v", res, err)
	}
	want := []string{"--connection", "machine", "run", "--rm", "--user", "1000", "-v", "/a:/b:ro,z", "-v", "/c:/d:z",
		"--entrypoint", "sh", "img", "-c", "id"}
	if got := readArgv(t, argv); !equal(got, want) {
		t.Errorf("argv = %q\nwant   %q", got, want)
	}
}

func TestRunExitCode(t *testing.T) {
	bin := fakeBin(t, "docker", "echo out; echo err >&2; exit 3\n")
	res, err := (&dockerEngine{binary: bin}).Run(context.Background(), RunRequest{Image: "img"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Stdout != "out\n" || res.Stderr != "err\n" {
		t.Errorf("result = %+v", res)
	}
}

func TestBuildPassesOutputThroughAndFailsOnExitCode(t *testing.T) {
	bin := fakeBin(t, "podman", "echo 'STEP 1/2: RUN false'; echo 'Error: building' >&2; exit 1\n")
	var out bytes.Buffer
	_, err := (&podmanEngine{binary: bin}).Build(context.Background(), BuildRequest{Platform: "linux/amd64"}, &out)
	if err == nil || !strings.Contains(err.Error(), "podman build failed") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(out.String(), "RUN false") || !strings.Contains(out.String(), "Error: building") {
		t.Errorf("output not passed through: %q", out.String())
	}
}

func TestBuildCancelKillsChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	bin := fakeBin(t, "docker", "echo $$ > "+pidFile+"\nexec sleep 30\n")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := (&dockerEngine{binary: bin}).Build(ctx, BuildRequest{Platform: "linux/amd64"}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("Build took %v to return after cancel", time.Since(start))
	}
	data, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if pid == 0 {
		t.Fatalf("no pid recorded: %q", data)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Errorf("child %d still exists after Build returned", pid)
	}
}
