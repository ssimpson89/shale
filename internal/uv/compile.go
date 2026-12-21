package uv

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
)

// CompileRequest describes one `uv pip compile` run.
type CompileRequest struct {
	PreviewOnly                                     bool // forbid source builds and revalidate cached metadata
	Binary, PythonVersion, PythonPlatform, CacheDir string
	// Index is the simple-API URL; Token, when set, is sent to it (see
	// pypi.Credentials).
	Index, Token string
	Requirements []lock.Requirement
	Previous     []lock.PythonPin // preferred pins, written as the existing output file
	Upgrade      []string         // package names, or "*" for all
}

// Compile resolves req.Requirements in a fresh temporary directory and
// returns the pins with hashes. On failure the error carries uv's stderr.
func Compile(ctx context.Context, req CompileRequest) ([]lock.PythonPin, error) {
	dir, err := os.MkdirTemp("", "shale-uv-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	var in strings.Builder
	for _, r := range req.Requirements {
		fmt.Fprintf(&in, "%s  # %s\n", r.Line, r.Source)
	}
	if err := os.WriteFile(filepath.Join(dir, "requirements.in"), []byte(in.String()), 0o644); err != nil {
		return nil, err
	}
	var prev strings.Builder
	for _, p := range req.Previous {
		fmt.Fprintf(&prev, "%s==%s\n", p.Name, p.Version)
	}
	if err := os.WriteFile(filepath.Join(dir, "requirements.txt"), []byte(prev.String()), 0o644); err != nil {
		return nil, err
	}

	args := []string{"pip", "compile", "requirements.in", "-o", "requirements.txt",
		"--python-version", req.PythonVersion, "--python-platform", req.PythonPlatform,
		"--generate-hashes", "--no-header",
		"--default-index", "shale=" + req.Index, "--cache-dir", req.CacheDir,
		"--no-managed-python", "--no-python-downloads", "--no-progress"}
	if req.PreviewOnly {
		args = append(args, "--no-build", "--refresh")
	}
	for _, u := range req.Upgrade {
		if u == "*" {
			args = append(args, "--upgrade")
		} else {
			args = append(args, "--upgrade-package", u)
		}
	}
	cmd := exec.CommandContext(ctx, req.Binary, args...)
	cmd.Dir = dir
	cmd.Env = uvEnv()
	if req.Token != "" {
		// uv sends these to the index named shale only.
		user, pass := pypi.Credentials(req.Token)
		cmd.Env = append(cmd.Env, "UV_INDEX_SHALE_USERNAME="+user, "UV_INDEX_SHALE_PASSWORD="+pass)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		failure := fmt.Errorf("uv pip compile failed: %w\n%s", err, strings.TrimSpace(stderr.String()))
		if req.PreviewOnly {
			return nil, fmt.Errorf("MCP preview disables Python source builds (--no-build). Packages that require a build backend need a compatible wheel: %w", failure)
		}
		return nil, failure
	}
	out, err := os.ReadFile(filepath.Join(dir, "requirements.txt"))
	if err != nil {
		return nil, err
	}
	return ParseCompiled(string(out))
}

// uvConnection are the UV_ variables uv 0.13 reads for TLS and timeouts.
// They change how uv connects, not what it resolves, so a corporate CA or a
// slow proxy works. (SSL_CERT_FILE and SSL_CERT_DIR pass through as well.)
var uvConnection = []string{"UV_NATIVE_TLS", "UV_SYSTEM_CERTS", "UV_HTTP_TIMEOUT", "UV_HTTP_RETRIES", "UV_REQUEST_TIMEOUT"}

// uvEnv is the environment for every uv invocation: the caller's
// environment without anything that changes resolution (other UV_*,
// VIRTUAL_ENV, PIP_*, PYTHONPATH), keeping proxy, certificate and
// uvConnection variables, plus UV_NO_CONFIG=1.
func uvEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(uvConnection, k) {
			env = append(env, kv)
			continue
		}
		if strings.HasPrefix(k, "UV_") || strings.HasPrefix(k, "PIP_") || k == "VIRTUAL_ENV" || k == "PYTHONPATH" {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "UV_NO_CONFIG=1")
}
