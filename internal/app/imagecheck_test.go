package app

import (
	"context"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

// runEngine answers Run by matching the script (the last argument) against
// handlers; an unmatched script succeeds with no output.
type runEngine struct {
	scriptedEngine                             // Build, Has and Save, unused here
	handlers       map[string]engine.RunResult // substring of the script -> result
	runs           []engine.RunRequest
	runErr         error
}

func (f *runEngine) Run(_ context.Context, req engine.RunRequest) (*engine.RunResult, error) {
	f.runs = append(f.runs, req)
	if f.runErr != nil {
		return nil, f.runErr
	}
	script := ""
	if len(req.Args) > 0 {
		script = req.Args[0]
	}
	for sub, res := range f.handlers {
		if strings.Contains(script, sub) {
			r := res
			return &r, nil
		}
	}
	return &engine.RunResult{}, nil
}

func resolvedDefault(t *testing.T, yml string) *spec.Merged {
	t.Helper()
	f, err := spec.Parse([]byte("schema: shale/v1\n" + yml))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func goodEngine() *runEngine {
	return &runEngine{handlers: map[string]engine.RunResult{
		"collection list": {Stdout: `{"/usr/share/ansible/collections/ansible_collections":{"ansible.posix":{"version":"2.2.2"}}}`},
	}}
}

func goodLock() *lock.VariantLock {
	return &lock.VariantLock{
		Collections: []lock.CollectionLock{{Name: "ansible.posix", Version: "2.2.2"}},
	}
}

var checkNames = []string{"ansible runs", "ansible-runner runs", "python imports", "ssh, ssh-agent and git", "collections",
	"entrypoint starts ansible-runner", "job as uid 1000690000:0 with a mounted workdir"}

func resultNames(rs []CheckResult) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func findResult(t *testing.T, rs []CheckResult, name string) CheckResult {
	t.Helper()
	for _, r := range rs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no result %q in %v", name, resultNames(rs))
	return CheckResult{}
}

func TestImageAllPass(t *testing.T) {
	e := goodEngine()
	rs := checkImage(t.Context(), e, "img", t.TempDir(), resolvedDefault(t, ""), goodLock())
	if got := strings.Join(resultNames(rs), "|"); got != strings.Join(checkNames, "|") {
		t.Fatalf("names = %s", got)
	}
	for _, r := range rs {
		if !r.OK {
			t.Errorf("%s failed: %s", r.Name, r.Detail)
		}
	}
	// The controller checks keep the image's entrypoint; the job runs as an
	// arbitrary uid in group 0 with a directory mounted over the workdir.
	for _, r := range e.runs {
		controller := len(r.Args) > 0 && (r.Args[0] == "ansible-runner" || r.Args[0] == "ansible")
		if controller != (len(r.Entrypoint) == 0) || (!controller && strings.Join(r.Entrypoint, " ") != strings.Join(shellBash, " ")) {
			t.Errorf("entrypoint = %v for %v", r.Entrypoint, r.Args)
		}
		if controller && r.Args[0] == "ansible" && (r.User != "1000690000:0" || len(r.Mounts) != 1 || r.Mounts[0].Dst != "/runner") {
			t.Errorf("job run = %+v", r)
		}
	}
}

func TestImageMissingCollection(t *testing.T) {
	e := goodEngine()
	vl := goodLock()
	vl.Collections = append(vl.Collections, lock.CollectionLock{Name: "community.general", Version: "10.0.0"})
	rs := checkImage(t.Context(), e, "img", t.TempDir(), resolvedDefault(t, ""), vl)
	r := findResult(t, rs, "collections")
	if r.OK || !strings.Contains(r.Detail, "community.general 10.0.0") {
		t.Fatalf("collections = %+v", r)
	}
	// A wrong version names both versions.
	vl.Collections = []lock.CollectionLock{{Name: "ansible.posix", Version: "2.3.0"}}
	r = findResult(t, checkImage(t.Context(), e, "img", t.TempDir(), resolvedDefault(t, ""), vl), "collections")
	if r.OK || !strings.Contains(r.Detail, "ansible.posix") || !strings.Contains(r.Detail, "2.2.2") || !strings.Contains(r.Detail, "2.3.0") {
		t.Fatalf("collections = %+v", r)
	}
}

// An image with no collections passes without asking ansible-galaxy, which
// fails when no collection path exists.
func TestImageNoCollections(t *testing.T) {
	e := goodEngine()
	vl := goodLock()
	vl.Collections = nil
	r := findResult(t, checkImage(t.Context(), e, "img", t.TempDir(), resolvedDefault(t, ""), vl), "collections")
	if !r.OK {
		t.Fatalf("collections = %+v", r)
	}
}

func TestImageUserCommands(t *testing.T) {
	e := goodEngine()
	cmds := []string{"receptor --version", "terraform version", "sudo -n true", "git lfs version"}
	e.handlers["terraform version"] = engine.RunResult{ExitCode: 127, Stderr: "terraform: command not found\n"}
	r := resolvedDefault(t, "test:\n  commands:\n    - receptor --version\n    - terraform version\n    - sudo -n true\n    - git lfs version\n")
	rs := checkImage(t.Context(), e, "img", t.TempDir(), r, goodLock())
	if len(rs) != len(checkNames)+4 {
		t.Fatalf("%d results: %v", len(rs), resultNames(rs))
	}
	for _, c := range cmds {
		res := findResult(t, rs, "test: "+c)
		if res.OK != (c != "terraform version") {
			t.Errorf("%s: %+v", c, res)
		}
	}
	// Each command is one argv element to bash -lc, never joined into another string.
	for _, run := range e.runs {
		if strings.Join(run.Entrypoint, " ") == strings.Join(userBash, " ") && len(run.Args) != 1 {
			t.Errorf("args = %q", run.Args)
		}
	}
	found := 0
	for _, run := range e.runs {
		if strings.Join(run.Entrypoint, " ") == strings.Join(userBash, " ") && run.Args[0] == "sudo -n true" {
			found++
		}
	}
	if found != 1 {
		t.Errorf("sudo -n true ran %d times as bash -lc", found)
	}
}

func TestImageCommandIsNotInterpolated(t *testing.T) {
	e := goodEngine()
	evil := `echo "$(id)"; echo 'x' && false`
	r := resolvedDefault(t, "test:\n  commands:\n    - |\n      "+evil+"\n")
	checkImage(t.Context(), e, "img", t.TempDir(), r, goodLock())
	last := e.runs[len(e.runs)-1]
	if strings.Join(last.Entrypoint, " ") != strings.Join(userBash, " ") || len(last.Args) != 1 || strings.TrimSpace(last.Args[0]) != evil {
		t.Fatalf("run = %+v", last)
	}
}

func TestImageInterpreterPathIsAParameterNotScriptText(t *testing.T) {
	e := goodEngine()
	r := resolvedDefault(t, "python:\n  interpreter: {path: /opt/py thon/bin/python3}\n")
	checkImage(t.Context(), e, "img", t.TempDir(), r, goodLock())
	for _, run := range e.runs {
		if len(run.Args) > 0 && strings.Contains(run.Args[0], "py thon") {
			t.Errorf("a path is in the script text: %q", run.Args[0])
		}
	}
}
