// Package engine detects and drives the container engine that builds images.
// It supports docker and podman, and buildah on Linux.
package engine

import (
	"context"
	"fmt"
	"io"
)

// State is what a probe found.
type State string

const (
	StateUsable   State = "usable"
	StateUnusable State = "unusable"
	StateStopped  State = "stopped"
	StateMissing  State = "missing"
	StateSkipped  State = "skipped"
)

// Status is the result of probing one engine.
type Status struct {
	Name    string
	Version string
	State   State
	Detail  string
	// Connection is the podman connection a build must name with
	// --connection; empty for docker and for a local podman.
	Connection string
	Chosen     bool
	// Source says how the engine was named: "flag", "env" or "auto".
	Source string
}

// Engine is the container engine shale build picked.
type Engine interface {
	// Build builds one image. The engine's own output goes to out as it
	// arrives; Build reports success or failure from the exit code and returns
	// the image ID.
	Build(ctx context.Context, req BuildRequest, out io.Writer) (imageID string, err error)
	Run(ctx context.Context, req RunRequest) (*RunResult, error)
	// Has reports whether the engine has a local image by this name.
	Has(ctx context.Context, image string) (bool, error)
	// Save writes a local image to file as a docker-archive tarball (what
	// docker save writes), for shale push.
	Save(ctx context.Context, image, file string) error
}

// BuildRequest describes one single-platform build. Labels are added to the
// image.
type BuildRequest struct {
	ContextDir, Containerfile, Tag, Platform string
	Labels                                   map[string]string
}

// RunRequest runs a command in an image.
type RunRequest struct {
	Image      string
	Entrypoint []string
	Args       []string
	Mounts     []Mount
	User       string
}

// Mount is a bind mount into a run.
type Mount struct {
	Src, Dst string
	ReadOnly bool
}

// RunResult is the outcome of a run.
type RunResult struct {
	ExitCode       int
	Stdout, Stderr string
}

// newDriver returns the driver for name ("docker", "podman" or "buildah").
// An empty binary means look the name up on PATH when probing.
func newDriver(name, binary string) (driver, error) {
	switch name {
	case "docker":
		return &dockerEngine{binary: binary}, nil
	case "podman":
		return &podmanEngine{binary: binary}, nil
	case "buildah":
		return &buildahEngine{binary: binary}, nil
	}
	return nil, fmt.Errorf("unknown engine %q: shale supports auto, docker, podman and buildah", name)
}
