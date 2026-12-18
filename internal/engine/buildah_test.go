package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// onOS makes the detection code believe it runs on name for this test.
func onOS(t *testing.T, name string) {
	t.Helper()
	old := goos
	goos = name
	t.Cleanup(func() { goos = old })
}

// withBuildah adds a copy of a testdata script as buildah to the PATH
// directory fakes made.
func withBuildah(t *testing.T, dir, src string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", src))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "buildah"), data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDetectBuildahOnLinux(t *testing.T) {
	onOS(t, "linux")
	cases := []struct {
		script, state, detail, version string
	}{
		{"buildah-rootless", "usable", "rootless, overlay storage", "1.46.1"},
		{"buildah-root", "usable", "root, overlay storage", "1.46.1"},
		{"buildah-nosubuid", "unusable", "rootless with no subordinate IDs: add your user to /etc/subuid and /etc/subgid and install newuidmap/newgidmap (shadow-utils or uidmap)", "1.33.7"},
	}
	for _, c := range cases {
		t.Run(c.script, func(t *testing.T) {
			withBuildah(t, fakes(t, "", ""), c.script)
			e, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
			b := byName(t, sts, "buildah")
			if string(b.State) != c.state || b.Detail != c.detail || b.Version != c.version {
				t.Errorf("buildah status = %+v", b)
			}
			if c.state == "usable" && (err != nil || engineName(e) != "buildah" || !b.Chosen) {
				t.Errorf("chosen %v, err %v", e, err)
			}
			if c.state != "usable" && (err == nil || !strings.Contains(err.Error(), "\n  buildah:  "+c.detail+"\n")) {
				t.Errorf("want an error that carries the buildah detail, got %v", err)
			}
		})
	}
}

func TestDetectBuildahIsLast(t *testing.T) {
	onOS(t, "linux")
	withBuildah(t, fakes(t, "", "podman-local"), "buildah-rootless")
	e, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err != nil || engineName(e) != "podman" {
		t.Fatalf("chosen %v, err %v", e, err)
	}
	if b := byName(t, sts, "buildah"); b.State != StateUsable || b.Chosen {
		t.Errorf("buildah status = %+v", b)
	}
}

func TestDetectBuildahNotOnMac(t *testing.T) {
	onOS(t, "darwin")
	dir := fakes(t, "", "")
	withBuildah(t, dir, "buildah-rootless")
	_, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, s := range sts {
		if s.Name == "buildah" {
			t.Errorf("auto probed buildah on macOS: %+v", s)
		}
	}
	_, _, err = DetectEnv(context.Background(), "buildah", "flag", Env{})
	if err == nil || err.Error() != "buildah builds only on Linux" {
		t.Errorf("explicit buildah on macOS: %v", err)
	}
}

func TestNothingUsableMessageLinux(t *testing.T) {
	onOS(t, "linux")
	fakes(t, "", "")
	_, sts, err := DetectEnv(context.Background(), "auto", "auto", Env{})
	if err == nil || !strings.HasPrefix(err.Error(), "no usable container engine found (looked for docker, podman and buildah)\n") ||
		!strings.Contains(err.Error(), "--engine docker, podman or buildah") {
		t.Errorf("error = %v", err)
	}
	if b := byName(t, sts, "buildah"); b.State != StateMissing {
		t.Errorf("buildah status = %+v", b)
	}
}

func TestBuildArgsBuildah(t *testing.T) {
	argv := filepath.Join(t.TempDir(), "argv")
	bin := fakeBin(t, "buildah", `prev=
for a in "$@"; do
  printf '%s\n' "$a" >> `+argv+`
  if [ "$prev" = --iidfile ]; then echo sha256:abc123 > "$a"; fi
  prev=$a
done
echo 'STEP 1/1: FROM scratch'
`)
	id, err := (&buildahEngine{binary: bin}).Build(context.Background(), BuildRequest{
		ContextDir: "/ctx", Containerfile: "/ctx/Containerfile", Tag: "localhost/shale/x:default-amd64", Platform: "linux/amd64",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got := readArgv(t, argv)
	for i := range got[:len(got)-1] {
		if got[i] == "--iidfile" {
			got[i+1] = "IID"
		}
	}
	want := []string{"build", "--layers", "--force-rm", "--format", "oci", "--security-opt", "label=disable", "--platform", "linux/amd64", "--iidfile", "IID",
		"-f", "/ctx/Containerfile", "-t", "localhost/shale/x:default-amd64", "/ctx"}
	if !equal(got, want) {
		t.Errorf("argv = %q\nwant   %q", got, want)
	}
	if id != "sha256:abc123" {
		t.Errorf("image id = %q", id)
	}
}

func TestBuildahBuildWithoutImageIDFails(t *testing.T) {
	bin := fakeBin(t, "buildah", "exit 0\n")
	_, err := (&buildahEngine{binary: bin}).Build(context.Background(), BuildRequest{Platform: "linux/amd64"}, io.Discard)
	if err == nil || err.Error() != "buildah build wrote no image ID" {
		t.Errorf("err = %v", err)
	}
}

// TestBuildahRun checks from, run and rm, that the command's exit code and
// output come back, and that the container is removed after a failing run.
func TestBuildahRun(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	bin := fakeBin(t, "buildah", `echo "$*" >> `+log+`
case "$1" in
  run) echo out; echo err >&2; exit 3 ;;
esac
`)
	res, err := (&buildahEngine{binary: bin}).Run(context.Background(), RunRequest{
		Image: "img", Entrypoint: []string{"/bin/bash", "-c"}, Args: []string{"id"}, User: "1000",
		Mounts: []Mount{{Src: "/a", Dst: "/b", ReadOnly: true}, {Src: "/c", Dst: "/d"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Stdout != "out\n" || res.Stderr != "err\n" {
		t.Errorf("result = %+v", res)
	}
	lines := readArgv(t, log)
	if len(lines) != 3 {
		t.Fatalf("calls = %q", lines)
	}
	name := strings.TrimPrefix(lines[0], "from --pull=never --quiet --name ")
	name = strings.TrimSuffix(name, " img")
	if !strings.HasPrefix(name, "shale-run-") || strings.Contains(name, " ") {
		t.Fatalf("from call = %q", lines[0])
	}
	if want := "run --user 1000 -v /a:/b:ro,z -v /c:/d:z " + name + " -- /bin/bash -c id"; lines[1] != want {
		t.Errorf("run call = %q\nwant       %q", lines[1], want)
	}
	if lines[2] != "rm "+name {
		t.Errorf("rm call = %q", lines[2])
	}
}

func TestBuildahRunFromFails(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	bin := fakeBin(t, "buildah", `echo "$*" >> `+log+`
echo 'Error: img: image not known' >&2; exit 125
`)
	_, err := (&buildahEngine{binary: bin}).Run(context.Background(), RunRequest{Image: "img", Entrypoint: []string{"true"}})
	if err == nil || err.Error() != "buildah from img: Error: img: image not known" {
		t.Errorf("err = %v", err)
	}
	if lines := readArgv(t, log); len(lines) != 1 {
		t.Errorf("calls after a failed from = %q", lines)
	}
	if _, err := (&buildahEngine{binary: bin}).Run(context.Background(), RunRequest{Image: "img"}); err == nil {
		t.Error("a run with no entrypoint should fail")
	}
}

// With no entrypoint in the request, buildah run gets the image's own.
func TestBuildahRunUsesTheImageEntrypoint(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	bin := fakeBin(t, "buildah", `echo "$*" >> `+log+`
case "$1" in
  inspect) echo '["/opt/builder/bin/entrypoint","dumb-init"]' ;;
esac
`)
	if _, err := (&buildahEngine{binary: bin}).Run(context.Background(), RunRequest{Image: "img", Args: []string{"ansible-runner", "--version"}}); err != nil {
		t.Fatal(err)
	}
	lines := readArgv(t, log)
	if len(lines) != 4 || !strings.HasSuffix(lines[2], " -- /opt/builder/bin/entrypoint dumb-init ansible-runner --version") {
		t.Errorf("calls = %q", lines)
	}
}
