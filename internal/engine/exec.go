package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// cancelGrace is how long a cancelled child has to exit after SIGINT before
// its process group is killed.
const cancelGrace = 10 * time.Second

// command builds a child that runs in its own process group. When ctx is
// cancelled the group gets SIGINT, and SIGKILL after cancelGrace if anything
// is still running. stop must be called once the child has been waited for.
func command(ctx context.Context, bin string, args ...string) (cmd *exec.Cmd, stop func()) {
	cmd = exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var killer atomic.Pointer[time.Timer]
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		killer.Store(time.AfterFunc(cancelGrace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }))
		return syscall.Kill(-pid, syscall.SIGINT)
	}
	cmd.WaitDelay = cancelGrace + 2*time.Second
	return cmd, func() {
		if t := killer.Load(); t != nil {
			t.Stop()
		}
	}
}

// capture runs bin and returns what it wrote. A cancelled ctx returns
// ctx.Err().
func capture(ctx context.Context, bin string, args ...string) (stdout, stderr string, err error) {
	cmd, stop := command(ctx, bin, args...)
	defer stop()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	if ctx.Err() != nil {
		return out.String(), errb.String(), ctx.Err()
	}
	return out.String(), errb.String(), err
}

// build runs a build command with everything it prints passed to out. Success
// is the exit code; a cancelled ctx returns ctx.Err().
func build(ctx context.Context, bin string, args []string, out io.Writer) error {
	cmd, stop := command(ctx, bin, args...)
	defer stop()
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// imageID returns the ID of a local image. prefix holds engine arguments that
// come before the subcommand.
func imageID(ctx context.Context, bin string, prefix []string, image string) (string, error) {
	args := append(slices.Clone(prefix), "image", "inspect", "--format", "{{.Id}}", image)
	out, errOut, err := capture(ctx, bin, args...)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("inspect %s: %s", image, failText(errOut, err))
	}
	return strings.TrimSpace(out), nil
}

// runImage runs a container to completion. A non-zero exit is a result, not an
// error.
func runImage(ctx context.Context, bin string, args []string) (*RunResult, error) {
	out, errOut, err := capture(ctx, bin, args...)
	res := &RunResult{Stdout: out, Stderr: errOut}
	if err == nil {
		return res, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return nil, err
}

func runArgs(req RunRequest) []string {
	args := []string{"run", "--rm"}
	if req.User != "" {
		args = append(args, "--user", req.User)
	}
	args = append(args, volumeArgs(req.Mounts)...)
	rest := req.Args
	if len(req.Entrypoint) > 0 {
		args = append(args, "--entrypoint", req.Entrypoint[0])
		rest = append(append([]string{}, req.Entrypoint[1:]...), req.Args...)
	}
	args = append(args, req.Image)
	return append(args, rest...)
}

// volumeArgs is one -v src:dst:[ro,]z per mount; docker, podman and buildah
// read it the same way. z relabels the source for SELinux, so an enforcing
// host lets the container use it; elsewhere it does nothing.
func volumeArgs(mounts []Mount) []string {
	var args []string
	for _, m := range mounts {
		opts := "z"
		if m.ReadOnly {
			opts = "ro,z"
		}
		args = append(args, "-v", m.Src+":"+m.Dst+":"+opts)
	}
	return args
}

// buildTail is the end of every engine's build command: the labels, -f, -t
// and the context.
func buildTail(req BuildRequest) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(req.Labels)) {
		out = append(out, "--label", k+"="+req.Labels[k])
	}
	return append(out, "-f", req.Containerfile, "-t", req.Tag, req.ContextDir)
}
