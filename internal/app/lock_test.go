package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// resolver returns a Settings whose resolver ignores the network and returns
// next, and records the options it was called with.
func resolver(next *lock.Lock, got *resolve.Options) Settings {
	return Settings{Resolve: func(_ context.Context, _ *spec.File, _ *lock.Lock, o resolve.Options) (*lock.Lock, error) {
		*got = o
		return next, nil
	}}
}

func TestUpdateDryRunWritesNothing(t *testing.T) {
	ws := testWorkspace(t)
	path := filepath.Join(ws.Dir, "shale.lock")
	data, err := lock.Encode(ws.Lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, data); err != nil {
		t.Fatal(err)
	}
	ws.LockText = data
	before, _ := os.ReadFile(path)
	oldLock := ws.Lock
	next := *ws.Lock
	next.Variants = map[string]*lock.VariantLock{"default": func() *lock.VariantLock {
		v := *ws.Lock.Variants["default"]
		v.Collections = []lock.CollectionLock{{Name: "ansible.posix", Version: "2.2.9"}}
		return &v
	}()}
	var got resolve.Options
	res, err := UpdateLock(t.Context(), ws, resolver(&next, &got), resolve.Options{Update: []string{"*"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || !slices.Contains(res.Summary, "+ collection ansible.posix 2.2.9") {
		t.Errorf("dry run must still report the change: %+v", res)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("shale.lock was written by a dry run")
	}
	if ws.Lock != oldLock {
		t.Error("workspace lock replaced by a dry run")
	}
	entries, _ := os.ReadDir(ws.Dir)
	if len(entries) != 2 { // shale.yml and shale.lock only
		t.Errorf("stray files: %v", entries)
	}
	if len(got.Update) != 1 || got.Update[0] != "*" {
		t.Errorf("options = %+v", got)
	}

	if _, err := UpdateLock(t.Context(), ws, resolver(&next, &got), resolve.Options{Update: []string{"*"}}, false); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); !strings.Contains(string(after), "2.2.9") {
		t.Error("shale.lock not written without --dry-run")
	}
}

// An edit made to shale.yml or shale.lock while shale was resolving is never
// overwritten: shale writes nothing and says to run again.
func TestWriteRefusesFilesChangedMeanwhile(t *testing.T) {
	for _, name := range []string{"shale.yml", "shale.lock"} {
		ws := testWorkspace(t)
		if err := os.WriteFile(filepath.Join(ws.Dir, "shale.yml"), ws.Text, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws.Dir, name), []byte("# edited meanwhile\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		next := *ws.Lock
		next.Variants = map[string]*lock.VariantLock{"default": {InputsHash: "changed"}}
		var got resolve.Options
		_, err := UpdateLock(t.Context(), ws, resolver(&next, &got), resolve.Options{}, false)
		if err == nil || err.Error() != name+" changed while shale was resolving; nothing written, run again" {
			t.Fatalf("%s: err = %v", name, err)
		}
		if b, _ := os.ReadFile(filepath.Join(ws.Dir, name)); string(b) != "# edited meanwhile\n" {
			t.Errorf("%s was overwritten", name)
		}
	}
}

// Two writing commands in one project: the second stops at once.
func TestExclusiveStopsASecondCommand(t *testing.T) {
	ws := testWorkspace(t)
	unlock, err := ws.Exclusive()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Exclusive(); err == nil || !strings.Contains(err.Error(), "another shale command is running") {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	unlock2, err := ws.Exclusive()
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	unlock2()
}

// A server's token comes from ansible-galaxy's variable for that server name
// and from nowhere else: shale.yml cannot name a variable.
func TestGalaxyTokenComesFromTheServersOwnVariable(t *testing.T) {
	env := map[string]string{
		"ANSIBLE_GALAXY_SERVER_MY_HUB_2_TOKEN": "secret",
		"GITHUB_TOKEN":                         "not for galaxy",
	}
	s := Settings{Getenv: func(k string) string { return env[k] }}
	c := s.galaxy(spec.GalaxyServer{Name: "my-hub.2", URL: "https://hub.example.com/api/"}).(*galaxy.Client)
	if c.Token != "secret" {
		t.Errorf("token = %q", c.Token)
	}
	c = s.galaxy(spec.GalaxyServer{Name: "other", URL: "https://x.example.com/api/"}).(*galaxy.Client)
	if c.Token != "" {
		t.Errorf("token = %q for a server with no variable", c.Token)
	}
}

func TestSummarizeLockChanges(t *testing.T) {
	vl := func(cols map[string]string, py map[string]string, sys ...string) *lock.VariantLock {
		v := &lock.VariantLock{Python: map[string]*lock.PythonLock{"linux/amd64": {}}}
		for n, ver := range cols {
			v.Collections = append(v.Collections, lock.CollectionLock{Name: n, Version: ver})
		}
		for n, ver := range py {
			v.Python["linux/amd64"].Wheels = append(v.Python["linux/amd64"].Wheels, lock.PythonPin{Name: n, Version: ver})
		}
		for _, n := range sys {
			v.System.Runtime = append(v.System.Runtime, lock.PackageSource{Name: n})
		}
		return v
	}
	old := &lock.Lock{Variants: map[string]*lock.VariantLock{"default": vl(
		map[string]string{"ansible.posix": "2.2.2", "community.general": "12.0.0"}, map[string]string{"Jinja2": "3.0", "boto3": "1.35"}, "git")}}
	next := &lock.Lock{Variants: map[string]*lock.VariantLock{"default": vl(
		map[string]string{"community.general": "13.4.0", "amazon.aws": "9.5.0"}, map[string]string{"jinja2": "3.0", "requests": "2.32"}, "git", "rsync")}}
	want := []string{
		"+ collection amazon.aws 9.5.0",
		"~ collection community.general 12.0.0 -> 13.4.0",
		"+ python requests 2.32",
		"+ system rsync",
		"- collection ansible.posix 2.2.2",
		"- python boto3 1.35",
	}
	if got := summarize(old, next); !slices.Equal(got, want) {
		t.Errorf("summary:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := summarize(nil, next); len(got) != 6 || got[0] != "+ collection amazon.aws 9.5.0" {
		t.Errorf("from no lock: %v", got)
	}
	old.Variants["default"].Base.Platforms = map[string]string{"linux/amd64": "sha256:aaaaaaaaaaaaaaaaaaaa"}
	next.Variants["default"].Base.Platforms = map[string]string{"linux/amd64": "sha256:bbbbbbbbbbbbbbbbbbbb"}
	if got := summarize(old, next); got[2] != "~ image base linux/amd64 aaaaaaaaaaaa -> bbbbbbbbbbbb" {
		t.Errorf("image digest: %v", got)
	}
	next.Variants["legacy"] = vl(nil, nil)
	if got := summarize(old, next); got[0] != "default: + collection amazon.aws 9.5.0" {
		t.Errorf("with two variants: %v", got)
	}
}
