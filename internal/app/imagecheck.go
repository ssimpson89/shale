package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

// CheckResult is the outcome of one image check.
type CheckResult struct {
	Name   string
	OK     bool
	Detail string
}

// shellBash runs a script from a fixed template; userBash runs one
// user-supplied command, passed as a single argument so no host shell and no
// string concatenation is involved. Both go through the image's entrypoint,
// as a job does: it gives a uid with no account a passwd entry and a
// writable HOME, without which ansible fails on /.ansible.
var (
	shellBash = []string{"/opt/builder/bin/entrypoint", "dumb-init", "/bin/bash", "-c"}
	userBash  = []string{"/opt/builder/bin/entrypoint", "dumb-init", "/bin/bash", "-lc"}
)

type imageCheck struct {
	ctx   context.Context
	e     engine.Engine
	image string
}

// script runs a fixed bash script whose variable parts (paths from shale.yml)
// arrive as the positional parameters "$1", "$2", ... so none of them is ever
// part of the script text.
func (c imageCheck) script(script string, params ...string) (string, error) {
	return c.run(engine.RunRequest{Entrypoint: shellBash, Args: append([]string{script, "shale"}, params...)})
}

// run runs a command in the image and returns its stdout. A non-zero exit or a
// failure to run is an error that carries a trimmed copy of the output.
func (c imageCheck) run(req engine.RunRequest) (string, error) {
	req.Image = c.image
	res, err := c.e.Run(c.ctx, req)
	if err != nil {
		return "", fmt.Errorf("run failed: %w", err)
	}
	if res.ExitCode != 0 {
		return res.Stdout, fmt.Errorf("exit %d%s", res.ExitCode, outputTail(res.Stderr, res.Stdout))
	}
	return res.Stdout, nil
}

// outputTail is ": <last output>" for a failed run, limited to 300 bytes.
func outputTail(parts ...string) string {
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(p) > 300 {
			p = "..." + p[len(p)-300:]
		}
		return ": " + p
	}
	return ""
}

func checkResult(name string, err error) CheckResult {
	if err != nil {
		return CheckResult{Name: name, Detail: err.Error()}
	}
	return CheckResult{Name: name, OK: true}
}

// checkImage checks a built image: ansible and ansible-runner run, the Python
// interpreter imports both, ssh, ssh-agent and git are there, every locked
// collection is installed, the image's own entrypoint starts ansible-runner,
// a job runs as an arbitrary uid in group 0 with a fresh /runner mounted (as
// a controller runs it), then the user's test.commands. scratch is a
// directory the engine can mount. Every check yields a result; none stops
// the others.
func checkImage(ctx context.Context, e engine.Engine, image, scratch string, r *spec.Merged, vl *lock.VariantLock) []CheckResult {
	c := imageCheck{ctx, e, image}
	var out []CheckResult
	_, err := c.script(`ansible --version`)
	out = append(out, checkResult("ansible runs", err))
	_, err = c.script(`ansible-runner --version`)
	out = append(out, checkResult("ansible-runner runs", err))
	_, err = c.script(`"$1" -c "import ansible, ansible_runner"`, r.Def.Python.Interpreter.Path)
	out = append(out, checkResult("python imports", err))
	_, err = c.script(`command -v ssh ssh-agent git`)
	out = append(out, checkResult("ssh, ssh-agent and git", err))
	out = append(out, c.collections(vl))
	_, err = c.run(engine.RunRequest{Args: []string{"ansible-runner", "--version"}})
	out = append(out, checkResult("entrypoint starts ansible-runner", err))
	out = append(out, c.controllerJob(scratch, r))

	for _, cmd := range r.Def.Test.Commands {
		_, err := c.run(engine.RunRequest{Entrypoint: userBash, Args: []string{cmd}})
		out = append(out, checkResult("test: "+cmd, err))
	}
	return out
}

// controllerUser is a uid like the ones OpenShift and container groups pick,
// in group 0.
const controllerUser = "1000690000:0"

// controllerJob runs a ping through the image's entrypoint as
// controllerUser, with an empty, writable directory mounted over the
// workdir, which is how controllers run jobs.
func (c imageCheck) controllerJob(scratch string, r *spec.Merged) CheckResult {
	const name = "job as uid " + controllerUser + " with " + "a mounted workdir"
	dir, err := os.MkdirTemp(scratch, "runner-")
	if err == nil {
		dir, err = filepath.Abs(dir) // engines read a relative path as a volume name
	}
	if err == nil {
		defer os.RemoveAll(dir)
		err = os.Chmod(dir, 0o777)
	}
	if err == nil {
		_, err = c.run(engine.RunRequest{
			User: controllerUser, Mounts: []engine.Mount{{Src: dir, Dst: r.Def.Options.Workdir}},
			Args: []string{"ansible", "localhost", "-c", "local", "-m", "ping"},
		})
	}
	return checkResult(name, err)
}

func (c imageCheck) collections(vl *lock.VariantLock) CheckResult {
	const name = "collections"
	if len(vl.Collections) == 0 {
		// ansible-galaxy fails when no collection path exists.
		return CheckResult{Name: name, OK: true}
	}
	out, err := c.script("ansible-galaxy collection list --format json")
	if err != nil {
		return checkResult(name, err)
	}
	// ansible-galaxy can print warnings before the JSON document.
	if i := strings.Index(out, "{"); i >= 0 {
		out = out[i:]
	}
	var paths map[string]map[string]struct{ Version string }
	if err := json.Unmarshal([]byte(out), &paths); err != nil {
		return CheckResult{Name: name, Detail: "ansible-galaxy output is not JSON: " + err.Error()}
	}
	got := map[string]string{}
	for _, cols := range paths {
		for n, v := range cols {
			got[n] = v.Version
		}
	}
	var bad []string
	for _, col := range vl.Collections {
		switch v, ok := got[col.Name]; {
		case !ok:
			bad = append(bad, fmt.Sprintf("%s %s is not installed", col.Name, col.Version))
		case v != col.Version:
			bad = append(bad, fmt.Sprintf("%s is %s, want %s", col.Name, v, col.Version))
		}
	}
	if len(bad) > 0 {
		return CheckResult{Name: name, Detail: strings.Join(bad, "; ")}
	}
	return CheckResult{Name: name, OK: true}
}
