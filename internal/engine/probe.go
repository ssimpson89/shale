package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// probeTimeout bounds every command a probe runs.
const probeTimeout = 5 * time.Second

var errProbeTimeout = errors.New("no answer in 5s")

// resolveBinary finds binary, or name on PATH when binary is empty.
func resolveBinary(binary, name string) (string, error) {
	if binary != "" {
		return binary, nil
	}
	return exec.LookPath(name)
}

// runProbe is capture with the probe timeout. A timeout returns
// errProbeTimeout.
func runProbe(ctx context.Context, bin string, args ...string) (stdout, stderr string, err error) {
	cctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	stdout, stderr, err = capture(cctx, bin, args...)
	if cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		err = errProbeTimeout
	}
	return stdout, stderr, err
}

// failText is the most useful one-line reason a command failed.
func failText(stderr string, err error) string {
	if s := strings.TrimSpace(stderr); s != "" {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[:i]
		}
		return s
	}
	return err.Error()
}

func timedOut(name string) string { return fmt.Sprintf("%s: %s", name, errProbeTimeout) }
