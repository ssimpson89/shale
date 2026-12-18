package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
)

type dockerEngine struct{ binary string }

// dockerVersion is the part of `docker version --format '{{json .}}'` the
// probe reads.
type dockerVersion struct {
	Client struct{ Version, Context string }
	Server *struct {
		Version    string
		Platform   struct{ Name string }
		Components []struct{ Name string }
	}
}

func (d *dockerEngine) probe(ctx context.Context, auto bool, env Env) Status {
	st := Status{Name: "docker"}
	bin, err := resolveBinary(d.binary, "docker")
	if err != nil {
		st.State, st.Detail = StateMissing, "docker not found on PATH"
		return st
	}

	// Work out where the daemon is before anything contacts it. DOCKER_HOST
	// overrides the context; reading the context is local.
	var out, errOut, endpoint string
	known, remote := false, false
	if env.DockerHost != "" {
		endpoint, known = env.DockerHost, true
	} else {
		out, errOut, err = runProbe(ctx, bin, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err == nil {
			endpoint, known = strings.TrimSpace(out), true
		} else if err == errProbeTimeout {
			st.State, st.Detail = StateUnusable, timedOut("docker context inspect")
			return st
		}
	}
	if known {
		if u, perr := url.Parse(endpoint); perr == nil && (u.Scheme == "tcp" || u.Scheme == "ssh") {
			remote = true
		}
	}
	if auto && remote {
		st.State, st.Detail = StateSkipped, "docker endpoint "+endpoint+" is remote"
		return st
	}
	if auto && !known {
		st.State, st.Detail = StateSkipped, "could not tell whether the docker endpoint is remote: "+failText(errOut, err)
		return st
	}

	out, errOut, err = runProbe(ctx, bin, "version", "--format", "{{json .}}")
	if err == errProbeTimeout {
		st.State, st.Detail = StateUnusable, timedOut("docker version")
		return st
	}
	var v dockerVersion
	if jerr := json.Unmarshal([]byte(out), &v); jerr != nil {
		st.State, st.Detail = StateUnusable, "docker version failed: "+failText(errOut, orErr(err, jerr))
		return st
	}
	ctxName := v.Client.Context
	st.Version = v.Client.Version
	if v.Server == nil {
		st.State, st.Detail = StateStopped, fmt.Sprintf("daemon not answering (context %s)", ctxName)
		return st
	}
	st.Version = v.Server.Version
	names := []string{v.Server.Platform.Name}
	for _, c := range v.Server.Components {
		names = append(names, c.Name)
	}
	for _, n := range names {
		if strings.Contains(strings.ToLower(n), "podman") {
			st.State = StateUnusable
			st.Detail = fmt.Sprintf("the docker context %s points at podman; use --engine podman", ctxName)
			return st
		}
	}

	if _, _, err = runProbe(ctx, bin, "buildx", "version"); err != nil {
		st.State = StateUnusable
		if err == errProbeTimeout {
			st.Detail = timedOut("docker buildx version")
		} else {
			st.Detail = "buildx missing"
		}
		return st
	}
	st.State = StateUsable
	st.Detail = fmt.Sprintf("context %s, buildx ok", ctxName)
	return st
}

func orErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

func dockerBuildArgs(req BuildRequest) []string {
	args := []string{"buildx", "build", "--progress=plain", "--provenance=false", "--sbom=false", "--load",
		"--platform", req.Platform}
	return append(args, buildTail(req)...)
}

func (d *dockerEngine) Build(ctx context.Context, req BuildRequest, out io.Writer) (string, error) {
	bin, err := resolveBinary(d.binary, "docker")
	if err != nil {
		return "", fmt.Errorf("docker not found on PATH")
	}
	if err := build(ctx, bin, dockerBuildArgs(req), out); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("docker build failed: %w", err)
	}
	return imageID(ctx, bin, nil, req.Tag)
}

func (d *dockerEngine) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	bin, err := resolveBinary(d.binary, "docker")
	if err != nil {
		return nil, fmt.Errorf("docker not found on PATH")
	}
	return runImage(ctx, bin, runArgs(req))
}
