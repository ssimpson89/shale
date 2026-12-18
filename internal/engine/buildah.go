package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// buildahEngine drives the buildah CLI. buildah is daemonless and always
// local (it has no remote mode), so there is nothing for auto to skip. It
// builds only on Linux.
type buildahEngine struct{ binary string }

func (b *buildahEngine) probe(ctx context.Context, _ bool, _ Env) Status {
	st := Status{Name: "buildah"}
	if goos != "linux" {
		st.State, st.Detail = StateUnusable, "buildah builds only on Linux"
		return st
	}
	bin, err := resolveBinary(b.binary, "buildah")
	if err != nil {
		st.State, st.Detail = StateMissing, "buildah not found on PATH"
		return st
	}

	out, errOut, err := runProbe(ctx, bin, "version", "--json")
	var v struct{ Version string }
	if err == nil {
		err = json.Unmarshal([]byte(out), &v)
	}
	if err != nil {
		st.State, st.Detail = StateUnusable, probeFail("buildah version", errOut, err)
		return st
	}
	st.Version = v.Version

	// buildah info opens the image store, and as a non-root user enters the
	// user namespace first: it is the real query.
	out, errOut, err = runProbe(ctx, bin, "info")
	var info struct {
		Host  struct{ Rootless bool }
		Store struct{ GraphDriverName string }
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &info)
	}
	if err != nil {
		st.State, st.Detail = StateUnusable, probeFail("buildah info", errOut, err)
		return st
	}
	mode := "root"
	if info.Host.Rootless {
		mode = "rootless"
		// Without subordinate IDs buildah maps only the user's own UID, and
		// dnf fails on the first file owned by anyone else.
		out, errOut, err = runProbe(ctx, bin, "unshare", "cat", "/proc/self/uid_map")
		if err != nil {
			st.State, st.Detail = StateUnusable, probeFail("buildah unshare", errOut, err)
			return st
		}
		if mappedIDs(out) <= 1 {
			st.State, st.Detail = StateUnusable, "rootless with no subordinate IDs: add your user to /etc/subuid and /etc/subgid and install newuidmap/newgidmap (shadow-utils or uidmap)"
			return st
		}
	}
	st.State = StateUsable
	st.Detail = fmt.Sprintf("%s, %s storage", mode, info.Store.GraphDriverName)
	return st
}

// probeFail is the detail for a probe command that timed out, failed or
// printed something unreadable.
func probeFail(what, stderr string, err error) string {
	if err == errProbeTimeout {
		return timedOut(what)
	}
	return what + " failed: " + failText(stderr, err)
}

// mappedIDs adds up the count column of a /proc/<pid>/uid_map.
func mappedIDs(uidMap string) int {
	n := 0
	for _, line := range strings.Split(uidMap, "\n") {
		if f := strings.Fields(line); len(f) == 3 {
			c, _ := strconv.Atoi(f[2])
			n += c
		}
	}
	return n
}

func buildahBuildArgs(req BuildRequest, iidFile string) []string {
	// label=disable: on an SELinux-enforcing host the RUN steps cannot read the
	// bind-mounted build context otherwise. --force-rm: with --layers, buildah
	// keeps the working container of a stage that has no instructions (the uv
	// and receptor stages) unless told to remove every stage's containers.
	args := []string{"build", "--layers", "--force-rm", "--format", "oci", "--security-opt", "label=disable", "--platform", req.Platform, "--iidfile", iidFile}
	return append(args, buildTail(req)...)
}

func (b *buildahEngine) Build(ctx context.Context, req BuildRequest, out io.Writer) (string, error) {
	bin, err := resolveBinary(b.binary, "buildah")
	if err != nil {
		return "", fmt.Errorf("buildah not found on PATH")
	}
	f, err := os.CreateTemp("", "shale-iid-*")
	if err != nil {
		return "", err
	}
	f.Close()
	defer os.Remove(f.Name())
	if err := build(ctx, bin, buildahBuildArgs(req, f.Name()), out); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("buildah build failed: %w", err)
	}
	id, err := os.ReadFile(f.Name())
	if err != nil || strings.TrimSpace(string(id)) == "" {
		return "", fmt.Errorf("buildah build wrote no image ID")
	}
	return strings.TrimSpace(string(id)), nil
}

// Run makes a working container from the image, runs the command in it and
// removes it, which is what `podman run --rm` does. buildah run does not
// apply the image's ENTRYPOINT, so with none in the request Run reads it from
// the image and puts it in front of the command.
func (b *buildahEngine) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	bin, err := resolveBinary(b.binary, "buildah")
	if err != nil {
		return nil, fmt.Errorf("buildah not found on PATH")
	}
	if len(req.Entrypoint) == 0 {
		out, errOut, err := capture(ctx, bin, "inspect", "--type", "image", "--format", "{{json .OCIv1.Config.Entrypoint}}", req.Image)
		if err == nil {
			err = json.Unmarshal([]byte(out), &req.Entrypoint)
		}
		if err != nil || len(req.Entrypoint) == 0 {
			return nil, fmt.Errorf("read the entrypoint of %s: %s", req.Image, failText(errOut, orErr(err, errors.New("the image has none"))))
		}
	}
	var r [6]byte
	_, _ = rand.Read(r[:])
	name := "shale-run-" + hex.EncodeToString(r[:])
	if _, errOut, err := capture(ctx, bin, "from", "--pull=never", "--quiet", "--name", name, req.Image); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("buildah from %s: %s", req.Image, failText(errOut, err))
	}
	defer func() {
		// Remove the container even when ctx was cancelled.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
		defer cancel()
		_, _, _ = capture(rctx, bin, "rm", name)
	}()
	return runImage(ctx, bin, buildahRunArgs(name, req))
}

func buildahRunArgs(container string, req RunRequest) []string {
	args := []string{"run"}
	if req.User != "" {
		args = append(args, "--user", req.User)
	}
	args = append(args, volumeArgs(req.Mounts)...)
	args = append(args, container, "--")
	return append(append(args, req.Entrypoint...), req.Args...)
}
