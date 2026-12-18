package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"runtime"
)

type podmanEngine struct {
	binary string
	// connection is the podman connection to pass as --connection, empty for
	// a plain local install. Detect sets it from the chosen probe's status;
	// probing itself never changes the driver.
	connection string
}

type podmanConnection struct {
	Name    string
	URI     string
	Default bool
}

// isLocalURI reports whether a connection URI points at this machine: a unix
// socket, or a loopback host (podman machine uses ssh://...@127.0.0.1).
func isLocalURI(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil {
		return false
	}
	if u.Scheme == "unix" {
		return true
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

func (p *podmanEngine) probe(ctx context.Context, auto bool, env Env) Status {
	st := Status{Name: "podman"}
	bin, err := resolveBinary(p.binary, "podman")
	if err != nil {
		st.State, st.Detail = StateMissing, "podman not found on PATH"
		return st
	}

	if auto && env.ContainerHost != "" && !isLocalURI(env.ContainerHost) {
		st.State, st.Detail = StateSkipped, "CONTAINER_HOST points at "+env.ContainerHost
		return st
	}

	// Listing connections reads podman's config; it does not contact the host.
	out, _, err := runProbe(ctx, bin, "system", "connection", "list", "--format", "json")
	if err == errProbeTimeout {
		st.State, st.Detail = StateUnusable, timedOut("podman system connection list")
		return st
	}
	var conns []podmanConnection
	if err == nil {
		if jerr := json.Unmarshal([]byte(out), &conns); jerr != nil {
			err = jerr
		}
	}
	if err != nil && auto {
		st.State, st.Detail = StateSkipped, "could not read podman connections, so cannot tell whether the default is remote: "+failText("", err)
		return st
	}
	var def *podmanConnection
	for i := range conns {
		if conns[i].Default {
			def = &conns[i]
		}
	}

	if auto && def == nil && len(conns) > 0 {
		st.State, st.Detail = StateSkipped, "podman has connections but none is the default"
		return st
	}

	infoArgs := []string{"info", "--format", "json"}
	if def != nil {
		st.Connection = def.Name
		if !isLocalURI(def.URI) && auto {
			st.State = StateSkipped
			st.Detail = fmt.Sprintf("default connection %s is remote", def.Name)
			return st
		}
		infoArgs = append([]string{"--connection", def.Name}, infoArgs...)
	}

	out, errOut, err := runProbe(ctx, bin, infoArgs...)
	if err == errProbeTimeout {
		st.State = StateUnusable
		if def != nil {
			st.Detail = fmt.Sprintf("connection %s: %s", def.Name, errProbeTimeout)
		} else {
			st.Detail = timedOut("podman info")
		}
		return st
	}
	if err != nil {
		if runtime.GOOS == "darwin" && !machineRunning(ctx, bin) {
			st.State, st.Detail = StateStopped, "start it with: podman machine start"
			return st
		}
		st.State, st.Detail = StateUnusable, "podman info failed: "+failText(errOut, err)
		return st
	}
	var info struct{ Version struct{ Version string } }
	if jerr := json.Unmarshal([]byte(out), &info); jerr != nil {
		st.State, st.Detail = StateUnusable, "podman info returned unreadable output"
		return st
	}
	st.Version = info.Version.Version
	st.State = StateUsable
	if def != nil {
		st.Detail = "connection " + def.Name
	} else {
		st.Detail = "local"
	}
	return st
}

// machineRunning reports whether any podman machine is running. When the
// list cannot be read it answers true so the caller reports the real error.
func machineRunning(ctx context.Context, bin string) bool {
	out, _, err := runProbe(ctx, bin, "machine", "list", "--format", "json")
	if err != nil {
		return true
	}
	var machines []struct{ Running bool }
	if json.Unmarshal([]byte(out), &machines) != nil {
		return true
	}
	for _, m := range machines {
		if m.Running {
			return true
		}
	}
	return false
}

// prefix is the engine arguments that come before the subcommand.
func (p *podmanEngine) prefix() []string {
	if p.connection != "" {
		return []string{"--connection", p.connection}
	}
	return nil
}

func (p *podmanEngine) buildArgs(req BuildRequest) []string {
	// label=disable: on an SELinux-enforcing host the RUN steps cannot read the
	// bind-mounted build context otherwise.
	args := append(p.prefix(), "build", "--layers", "--format", "oci", "--security-opt", "label=disable", "--platform", req.Platform)
	return append(args, buildTail(req)...)
}

func (p *podmanEngine) Build(ctx context.Context, req BuildRequest, out io.Writer) (string, error) {
	bin, err := resolveBinary(p.binary, "podman")
	if err != nil {
		return "", fmt.Errorf("podman not found on PATH")
	}
	if err := build(ctx, bin, p.buildArgs(req), out); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("podman build failed: %w", err)
	}
	return imageID(ctx, bin, p.prefix(), req.Tag)
}

func (p *podmanEngine) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	bin, err := resolveBinary(p.binary, "podman")
	if err != nil {
		return nil, fmt.Errorf("podman not found on PATH")
	}
	return runImage(ctx, bin, append(p.prefix(), runArgs(req)...))
}
