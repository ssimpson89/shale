package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const addYML = "schema: shale/v1\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20,<2.21\"\ncollections: {}\n"

func eeYML(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// shale add works out the kind: namespace.name is a collection; anything else
// says so with --python or --system.
func TestAddInfersKind(t *testing.T) {
	f := useFakes(t)
	dir := project(t, addYML)

	code, out, errb := exec(t, "--dir", dir, "add", "community.general")
	if code != 0 {
		t.Fatalf("collection: code %d out %q err %q", code, out, errb)
	}
	if got := eeYML(t, dir); !strings.Contains(got, `community.general: ">=13.4.0,<14"`) {
		t.Errorf("shale.yml:\n%s", got)
	}
	if !strings.Contains(out, "Wrote shale.yml.") || !strings.Contains(out, "Wrote shale.lock.") {
		t.Errorf("stdout = %q", out)
	}
	if strings.Join(f.touched, ",") != "pypi,galaxy,resolve" {
		t.Errorf("touched %v", f.touched)
	}

	// A python or system name needs its flag, and several names are one edit.
	if code, _, _ = exec(t, "--dir", dir, "add", "boto3@>=1.34", "httpx", "--python"); code != 0 {
		t.Fatalf("python: code %d", code)
	}
	if code, _, _ = exec(t, "--dir", dir, "add", "sshpass", "--system"); code != 0 {
		t.Fatalf("system: code %d", code)
	}
	got := eeYML(t, dir)
	for _, want := range []string{`boto3: ">=1.34"`, "httpx:", "- sshpass"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); err != nil {
		t.Errorf("shale.lock not written: %v", err)
	}
}

func TestAddWithoutKindIsAUsageError(t *testing.T) {
	f := useFakes(t)
	dir := project(t, addYML)
	for _, tc := range []struct{ args, want string }{
		{"add boto3", `"boto3" is not a collection name (namespace.name); say what it is with --python or --system`},
		{"add boto3 --python --system", "--python and --system cannot be used together"},
		{"add community.general@ ", "a version is name@range"},
		{"add sshpass@1 --system", "system packages take no version"},
		{"remove boto3@1 --python", "a version is name@range when adding"},
	} {
		code, _, errb := exec(t, append([]string{"--dir", dir}, strings.Fields(tc.args)...)...)
		if code != exitUsage || !strings.Contains(errb, tc.want) {
			t.Errorf("%s: code %d, stderr %q", tc.args, code, errb)
		}
	}
	if eeYML(t, dir) != addYML || len(f.touched) != 0 {
		t.Errorf("work was done: %v", f.touched)
	}
}

func TestRemoveInfersKind(t *testing.T) {
	useFakes(t)
	dir := project(t, readYML+"python:\n  packages:\n    boto3:\nsystem:\n  runtime: [rsync]\n")
	code, out, errb := exec(t, "--dir", dir, "remove", "ansible.posix")
	if code != 0 || !strings.Contains(out, "-  ansible.posix") {
		t.Fatalf("collection: code %d out %q err %q", code, out, errb)
	}
	// No flag needed: shale.yml says what boto3 and rsync are.
	if code, _, errb = exec(t, "--dir", dir, "remove", "boto3"); code != 0 {
		t.Fatalf("python: code %d err %q", code, errb)
	}
	if code, _, errb = exec(t, "--dir", dir, "remove", "rsync", "--variant", "legacy"); code != exitFailed || !strings.Contains(errb, "move it into the variants that need it") {
		t.Fatalf("system: code %d err %q", code, errb)
	}
	got := eeYML(t, dir)
	if strings.Contains(got, "ansible.posix") || strings.Contains(got, "boto3") || !strings.Contains(got, "runtime: [rsync]") {
		t.Errorf("shale.yml:\n%s", got)
	}
	// A name that is two kinds needs the flag.
	dir2 := project(t, readYML+"python:\n  packages:\n    git:\nsystem:\n  runtime: [git]\n")
	if code, _, errb = exec(t, "--dir", dir2, "remove", "git"); code != exitFailed || !strings.Contains(errb, "more than one kind (python, system); say which with --python or --system") {
		t.Errorf("ambiguous: code %d err %q", code, errb)
	}
	if code, _, errb = exec(t, "--dir", dir2, "remove", "git", "--system"); code != 0 {
		t.Errorf("--system: code %d err %q", code, errb)
	}
	// Something that is not there is a failure, not a usage error.
	if code, _, errb = exec(t, "--dir", dir, "remove", "no.such"); code != exitFailed || !strings.Contains(errb, "no.such is not in shale.yml") {
		t.Errorf("code %d err %q", code, errb)
	}
}

func TestAddUnknownCollectionHintsPython(t *testing.T) {
	useFakes(t)
	dir := project(t, addYML)
	code, _, errb := exec(t, "--dir", dir, "add", "zope.interface")
	if code != exitFailed || !strings.Contains(errb, "zope.interface not found on galaxy.ansible.com; check the spelling (a Python package needs --python)") {
		t.Errorf("code %d err %q", code, errb)
	}
}

func TestUpdateDryRunWritesNothing(t *testing.T) {
	f := useFakes(t)
	dir := project(t, addYML)
	code, out, errb := exec(t, "--dir", dir, "update", "--dry-run")
	if code != 0 || !strings.Contains(out, "Dry run: shale.lock was not written.") || !strings.Contains(out, "+") {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); err == nil {
		t.Error("--dry-run wrote shale.lock")
	}
	if eeYML(t, dir) != addYML {
		t.Error("--dry-run changed shale.yml")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("stray files: %v", entries)
	}
	if f.touched[0] != "resolve" {
		t.Errorf("touched %v", f.touched)
	}
	if o := f.opts[0]; len(o.Update) != 1 || o.Update[0] != "*" || !o.RefreshSystem {
		t.Errorf("update with no names should move everything: %+v", o)
	}
	exec(t, "--dir", dir, "update", "--dry-run", "ansible.posix")
	if o := f.opts[1]; len(o.Update) != 1 || o.Update[0] != "ansible.posix" || o.RefreshSystem {
		t.Errorf("update with a name should move only it: %+v", o)
	}
	exec(t, "--dir", dir, "update", "--dry-run", "base")
	if o := f.opts[2]; len(o.Update) != 0 || !o.RefreshBase || o.RefreshSystem {
		t.Errorf("update base should refresh only the base image: %+v", o)
	}
	// Without --dry-run it writes.
	if code, out, _ = exec(t, "--dir", dir, "update"); code != 0 || !strings.Contains(out, "Wrote shale.lock.") {
		t.Fatalf("code %d out %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); err != nil {
		t.Error(err)
	}
}

// An edit prints what changed in shale.lock as a short summary, not the diff.
func TestAddSummarizesTheLockChange(t *testing.T) {
	useFakes(t)
	dir := project(t, addYML)
	code, out, errb := exec(t, "--dir", dir, "add", "boto3@>=1.34", "--python")
	if code != 0 {
		t.Fatalf("code %d err %q", code, errb)
	}
	if !strings.Contains(out, "+ python ansible-core 2.20.1\n+ python pip 26.0.1\nWrote shale.lock.\n") || strings.Contains(out, "--- shale.lock") {
		t.Errorf("stdout = %q", out)
	}
}

// An edit that changes nothing is an error, not a quiet success.
func TestAddThatChangesNothingFails(t *testing.T) {
	useFakes(t)
	dir := project(t, addYML)
	if code, _, errb := exec(t, "--dir", dir, "add", "boto3@>=1.34", "--python"); code != 0 {
		t.Fatalf("first add: code %d err %q", code, errb)
	}
	code, out, errb := exec(t, "--dir", dir, "add", "boto3@>=1.34", "--python")
	if code != exitFailed || !strings.Contains(errb, "changes nothing") || strings.Contains(out, "unchanged") {
		t.Errorf("code %d out %q err %q", code, out, errb)
	}
}
