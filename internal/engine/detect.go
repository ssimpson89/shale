package engine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
)

// driver is implemented by docker, podman and buildah. auto is true when the
// engine was not named, which is when remote endpoints must not be contacted.
type driver interface {
	Engine
	probe(ctx context.Context, auto bool, env Env) Status
}

// Env carries the environment values that can point an engine at a remote
// host. The caller reads them; this package does not.
type Env struct{ DockerHost, ContainerHost string }

// goos is runtime.GOOS; tests replace it to exercise the Linux-only paths.
var goos = runtime.GOOS

// installHint says how to get an engine that is not on PATH.
var installHint = map[string]map[string]string{
	"linux": {
		"docker":  "install Docker with buildx and start it",
		"podman":  "install podman",
		"buildah": "install buildah; as a non-root user, add your user to /etc/subuid and /etc/subgid",
	},
	"darwin": {
		"docker": "start Docker Desktop, colima or OrbStack, or install Docker with buildx",
		"podman": "install podman; on macOS also run: podman machine start",
	},
}

// noEngine is the error when auto finds nothing usable: one line per engine
// with what its probe found, or how to install it when it is missing.
func noEngine(statuses []Status) error {
	var names []string
	for _, st := range statuses {
		names = append(names, st.Name)
	}
	msg := "no usable container engine found (looked for " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + ")"
	for _, st := range statuses {
		what := st.Detail
		if hint := installHint[goos][st.Name]; st.State == StateMissing && hint != "" {
			what = hint
		}
		msg += fmt.Sprintf("\n  %-9s %s", st.Name+":", what)
	}
	if len(names) == 2 {
		return errors.New(msg + "\n  override: --engine docker or --engine podman, or set SHALE_ENGINE")
	}
	return errors.New(msg + "\n  override: --engine docker, podman or buildah, or set SHALE_ENGINE")
}

// DetectEnv picks the engine to use. setting is "auto" (or empty), "docker",
// "podman" or "buildah"; source says where the setting came from ("flag", "env" or
// "auto"). Under auto it probes every engine and takes the first usable one
// in the order docker, podman, then buildah on Linux only; remote engines are skipped without being
// contacted. An explicit setting probes only that engine and fails with the
// probe's detail when it is not usable. The statuses are returned even on
// error. env carries DOCKER_HOST and CONTAINER_HOST, which can point an
// engine at a remote host.
func DetectEnv(ctx context.Context, setting, source string, env Env) (Engine, []Status, error) {
	auto := setting == "" || setting == "auto"
	names := []string{"docker", "podman"}
	if goos == "linux" {
		names = append(names, "buildah")
	}
	if !auto {
		names = []string{setting}
	} else {
		source = "auto"
	}
	var engines []driver
	for _, n := range names {
		e, err := newDriver(n, "")
		if err != nil {
			return nil, nil, err
		}
		engines = append(engines, e)
	}

	statuses := make([]Status, len(engines))
	var wg sync.WaitGroup
	for i, e := range engines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = e.probe(ctx, auto, env)
			statuses[i].Source = source
		}()
	}
	wg.Wait()

	for i, st := range statuses {
		if st.State == StateUsable {
			statuses[i].Chosen = true
			if pe, ok := engines[i].(*podmanEngine); ok {
				pe.connection = statuses[i].Connection
			}
			return engines[i], statuses, nil
		}
	}
	if !auto {
		return nil, statuses, fmt.Errorf("%s", statuses[0].Detail)
	}
	return nil, statuses, noEngine(statuses)
}
