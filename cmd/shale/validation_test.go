package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const invalidYML = `schema: shale/v1
base: {image: rockylinux/rockylinux:9}
ansible_core: ">=2.18"
collections:
  posix: "1.0.0"
  ansible.posix: "2.2.2"
`

// shale.yml is validated once, when the workspace is opened. Every command that
// reads it prints the same errors, with the line, and does nothing else.
func TestInvalidShaleYmlStopsEveryCommandBeforeOtherWork(t *testing.T) {
	buildEnv(t)
	f := useFakes(t)
	for _, args := range [][]string{
		{"add", "community.general"}, {"add", "boto3", "--python"}, {"remove", "ansible.posix"},
		{"update"}, {"update", "--dry-run"}, {"build"}, {"build", "--locked"}, {"build", "--no-test"},
		{"show"}, {"show", "ansible.posix"}, {"check"},
	} {
		dir := project(t, invalidYML)
		code, out, errb := exec(t, append([]string{"--dir", dir}, args...)...)
		want := `error: shale.yml:5: collections.posix: write collections as namespace.name, for example ansible.posix`
		if code != exitFailed || !strings.Contains(errb, want) {
			t.Errorf("%v: code %d, stderr %q", args, code, errb)
		}
		if out != "" {
			t.Errorf("%v: stdout %q", args, out)
		}
		if got := eeYML(t, dir); got != invalidYML {
			t.Errorf("%v: shale.yml changed:\n%s", args, got)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Errorf("%v: files written: %v", args, entries)
		}
		if _, err := os.Stat(filepath.Join(dir, ".shale")); err == nil {
			t.Errorf("%v: .shale created", args)
		}
	}
	if len(f.touched) != 0 {
		t.Errorf("network, lock or engine work was done: %v", f.touched)
	}
}

func TestEveryProblemIsListedAndParseErrorsHaveOnePrefix(t *testing.T) {
	dir := project(t, invalidYML+"files:\n  - {src: ../x, dest: rel}\n")
	_, _, errb := exec(t, "--dir", dir, "show")
	for _, want := range []string{"shale.yml:5: collections.posix:", "shale.yml:8: files[0].src:", "shale.yml:8: files[0].dest:"} {
		if !strings.Contains(errb, want) {
			t.Errorf("missing %q in\n%s", want, errb)
		}
	}
	dir = project(t, "schema: shale/v1\nbogus: 1\n")
	if _, _, errb = exec(t, "--dir", dir, "check"); errb != "error: shale.yml:2: bogus: unknown key\n" {
		t.Errorf("parse error: %q", errb)
	}
}

func TestMissingProjectIsAUsageError(t *testing.T) {
	for _, c := range []string{"show", "check", "update", "build"} {
		if code, _, errb := exec(t, "--dir", t.TempDir(), c); code != 2 || !strings.HasPrefix(errb, "error: no shale.yml in") {
			t.Errorf("%s: code %d err %q", c, code, errb)
		}
	}
	if code, _, errb := exec(t, "--dir", t.TempDir(), "add", "a.b"); code != 2 || !strings.Contains(errb, "run shale init, or shale init --from ansible-builder") {
		t.Errorf("add: code %d err %q", code, errb)
	}
}

func TestUnknownVariantIsAUsageError(t *testing.T) {
	dir := project(t, readYML)
	for _, args := range [][]string{
		{"show", "--variant", "nope"}, {"add", "a.b", "--variant", "nope"}, {"remove", "ansible.posix", "--variant", "nope"},
	} {
		code, _, errb := exec(t, append([]string{"--dir", dir}, args...)...)
		if code != exitUsage || !strings.Contains(errb, `unknown variant "nope"`) {
			t.Errorf("%v: code %d, stderr %q", args, code, errb)
		}
	}
}
