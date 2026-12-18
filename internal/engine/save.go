package engine

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// listed runs an image listing that prints the image's ID when it is there
// and nothing when it is not.
func listed(ctx context.Context, bin string, args ...string) (bool, error) {
	out, errOut, err := capture(ctx, bin, args...)
	if err != nil {
		if ctx.Err() != nil {
			return false, err
		}
		return false, fmt.Errorf("%s %s: %s", bin, args[0], failText(errOut, err))
	}
	return strings.TrimSpace(out) != "", nil
}

// save runs an engine command that writes an image to an archive.
func save(ctx context.Context, bin string, args []string, image string) error {
	if _, errOut, err := capture(ctx, bin, args...); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return fmt.Errorf("save %s: %s", image, failText(errOut, err))
	}
	return nil
}

func (d *dockerEngine) Has(ctx context.Context, image string) (bool, error) {
	bin, err := resolveBinary(d.binary, "docker")
	if err != nil {
		return false, fmt.Errorf("docker not found on PATH")
	}
	return listed(ctx, bin, "image", "ls", "-q", image)
}

func (d *dockerEngine) Save(ctx context.Context, image, file string) error {
	bin, err := resolveBinary(d.binary, "docker")
	if err != nil {
		return fmt.Errorf("docker not found on PATH")
	}
	return save(ctx, bin, []string{"save", "-o", file, image}, image)
}

func (p *podmanEngine) Has(ctx context.Context, image string) (bool, error) {
	bin, err := resolveBinary(p.binary, "podman")
	if err != nil {
		return false, fmt.Errorf("podman not found on PATH")
	}
	// podman image exists answers with its exit code: 0 there, 1 not there.
	_, errOut, err := capture(ctx, bin, append(p.prefix(), "image", "exists", image)...)
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.As(err, &exitErr) && exitErr.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("podman image exists: %s", failText(errOut, err))
}

func (p *podmanEngine) Save(ctx context.Context, image, file string) error {
	bin, err := resolveBinary(p.binary, "podman")
	if err != nil {
		return fmt.Errorf("podman not found on PATH")
	}
	return save(ctx, bin, append(p.prefix(), "save", "--format", "docker-archive", "-o", file, image), image)
}

func (b *buildahEngine) Has(ctx context.Context, image string) (bool, error) {
	bin, err := resolveBinary(b.binary, "buildah")
	if err != nil {
		return false, fmt.Errorf("buildah not found on PATH")
	}
	// buildah images <name> fails for a missing name; the filter answers with
	// nothing instead.
	return listed(ctx, bin, "images", "-q", "--filter", "reference="+image)
}

func (b *buildahEngine) Save(ctx context.Context, image, file string) error {
	bin, err := resolveBinary(b.binary, "buildah")
	if err != nil {
		return fmt.Errorf("buildah not found on PATH")
	}
	return save(ctx, bin, []string{"push", "--quiet", image, "docker-archive:" + file}, image)
}
