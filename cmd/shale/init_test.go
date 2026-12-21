package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/spec"
)

func TestInitWritesAStarter(t *testing.T) {
	dir := t.TempDir()
	code, out, errb := exec(t, "--dir", dir, "init")
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	b, err := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nplatforms: ["+app.NativePlatform()+"]\n") || !strings.Contains(string(b), "\ncollections:\n  # amazon.aws") {
		t.Errorf("shale.yml:\n%s", b)
	}
	// Uncommenting the examples gives a valid file.
	un := regexp.MustCompile(`(?m)^(\s*)# (\s*)([a-z_.]+:|- )`).ReplaceAllString(string(b), "$1$2$3")
	f, err := spec.Parse([]byte(un))
	if err != nil || len(spec.Validate(f)) > 0 || len(f.Shared.Collections) != 3 || len(f.Shared.Test.Commands) != 1 {
		t.Errorf("uncommented starter: %v\n%s", err, un)
	}
	if strings.Contains(string(b), "ariant") || !strings.Contains(string(b), "docs/shale.yml.reference") {
		t.Errorf("starter header:\n%s", b)
	}
	f, err = spec.Parse(b)
	if err != nil || len(spec.Validate(f)) > 0 {
		t.Errorf("init output does not validate: %v", err)
	}
	if !strings.Contains(out, "shale add <namespace.name>") || strings.Contains(out, "shale lock") {
		t.Errorf("next steps in %q", out)
	}
}

func TestInitRefusesExistingUnlessForce(t *testing.T) {
	dir := project(t, "schema: shale/v1\n")
	code, _, errb := exec(t, "--dir", dir, "init")
	if code != exitFailed || !strings.Contains(errb, "error: shale.yml already exists in "+dir) {
		t.Errorf("code %d err %q", code, errb)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if string(b) != "schema: shale/v1\n" {
		t.Errorf("existing file changed: %q", b)
	}
	if code, _, errb = exec(t, "--dir", dir, "init", "--force"); code != 0 {
		t.Fatalf("--force: code %d err %q", code, errb)
	}
	if b, _ = os.ReadFile(filepath.Join(dir, "shale.yml")); !strings.Contains(string(b), "schema: shale/v1\nimage: ghcr.io/example/my-ee") {
		t.Errorf("--force did not replace: %q", b)
	}
}

func TestInitArgumentNeedsFrom(t *testing.T) {
	dir := t.TempDir()
	if code, _, errb := exec(t, "--dir", dir, "init", "somewhere"); code != exitUsage || !strings.Contains(errb, "--from ansible-builder") {
		t.Errorf("code %d err %q", code, errb)
	}
	if code, _, errb := exec(t, "--dir", dir, "init", "--from", "pipenv"); code != exitUsage || !strings.Contains(errb, `unknown --from "pipenv"`) {
		t.Errorf("code %d err %q", code, errb)
	}
}

func exampleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "examples", "ascender", "ansible-builder"))); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInitFromAnsibleBuilder(t *testing.T) {
	dir := exampleDir(t)
	code, out, errb := exec(t, "init", "--from", "ansible-builder", dir)
	if code != 0 {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	b, err := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if err != nil {
		t.Fatalf("shale.yml not written: %v\n%s", err, errb)
	}
	if !strings.HasPrefix(string(b), "# Imported from ansible-builder by shale init --from ansible-builder") || strings.Contains(string(b), "shale lock") {
		t.Errorf("header: %.200s", b)
	}
	if !strings.Contains(out, "steps copied verbatim, review them") || !strings.Contains(out, "Wrote ") {
		t.Errorf("out %q", out)
	}
	if _, err := spec.Parse(b); err != nil {
		t.Errorf("result does not parse: %v", err)
	}
	// Refuses to replace it; --force replaces it.
	code, _, errb = exec(t, "init", "--from", "ansible-builder", dir)
	if code != exitFailed || !strings.Contains(errb, "shale.yml already exists") {
		t.Errorf("second run: code %d err %q", code, errb)
	}
	os.WriteFile(filepath.Join(dir, "shale.yml"), []byte("mine\n"), 0o644)
	if code, _, errb = exec(t, "init", "--from", "ansible-builder", dir, "--force"); code != 0 {
		t.Fatalf("force: code %d err %q", code, errb)
	}
	if b, _ = os.ReadFile(filepath.Join(dir, "shale.yml")); !strings.HasPrefix(string(b), "# Imported from ansible-builder") {
		t.Errorf("force did not replace: %q", b)
	}
}

func TestInitFromAnsibleBuilderUsesDirFlag(t *testing.T) {
	src, dst := exampleDir(t), t.TempDir()
	code, out, errb := exec(t, "--dir", dst, "init", "--from", "ansible-builder", src)
	if code != 0 || !strings.Contains(out, "file paths in shale.yml are relative to") {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	if _, err := os.Stat(filepath.Join(dst, "shale.yml")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(src, "shale.yml")); err == nil {
		t.Error("shale.yml written next to the source despite --dir")
	}
}

func TestInitFromAnsibleBuilderWithoutFiles(t *testing.T) {
	if code, _, errb := exec(t, "init", "--from", "ansible-builder", t.TempDir()); code != exitFailed || !strings.HasPrefix(errb, "error: ") {
		t.Errorf("code %d err %q", code, errb)
	}
}

func TestInitQuickstart(t *testing.T) {
	dir := t.TempDir()
	code, out, errb := exec(t, "--dir", dir, "init", "--quickstart")
	if code != 0 || !strings.Contains(out, "shale build") || strings.Contains(out, "shale add") {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	ws, err := app.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d := ws.File.Shared
	if len(ws.File.Platforms) != 1 || ws.File.Platforms[0] != app.NativePlatform() ||
		d.Base == nil || d.Base.Image != "rockylinux/rockylinux:10" || d.Base.Update == nil || !*d.Base.Update ||
		d.AnsibleCore != ">=2.21,<2.22" || len(d.Steps) != 0 {
		t.Fatalf("unexpected quickstart base or build settings: %+v", ws.File)
	}
	if len(d.Collections) != 2 || d.Collections["ansible.posix"].Version == "" || d.Collections["community.general"].Version == "" ||
		d.Python == nil || d.Python.Packages["jmespath"] == "" ||
		d.System == nil || len(d.System.Runtime) != 1 || d.System.Runtime[0].Name != "rsync" {
		t.Fatalf("missing quickstart dependencies: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); !os.IsNotExist(err) {
		t.Errorf("init should only write shale.yml, got lock stat error %v", err)
	}
	if code, _, errb := exec(t, "--dir", dir, "init", "--quickstart"); code != exitFailed || !strings.Contains(errb, "already exists") {
		t.Errorf("second init: code %d err %q", code, errb)
	}
}

func TestInitQuickstartConflictsWithImport(t *testing.T) {
	dir := t.TempDir()
	code, _, errb := exec(t, "--dir", dir, "init", "--quickstart", "--from", "ansible-builder")
	if code != exitUsage || !strings.Contains(errb, "quickstart") || !strings.Contains(errb, "from") {
		t.Errorf("code %d err %q", code, errb)
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.yml")); !os.IsNotExist(err) {
		t.Errorf("conflicting flags should not write shale.yml: %v", err)
	}
}
