package ansiblebuilder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/spec"
)

func TestImportExample(t *testing.T) {
	yml, rep, err := Convert("../../examples/ascender/ansible-builder")
	if err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse(yml)
	if err != nil {
		t.Fatalf("%v\n%s", err, yml)
	}
	for _, x := range spec.Validate(f) {
		t.Errorf("validate: %s: %s", x.Path, x.Message)
	}
	// The file with the newest ansible-core is the default.
	if got := f.VariantNames(); !slices.Equal(got, []string{"default", "2-16"}) {
		t.Fatalf("variants %v\n%s", got, yml)
	}
	cur, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.Merged("2-16")
	if err != nil {
		t.Fatal(err)
	}
	if cur.Def.AnsibleCore != ">=2.20.0,<2.21" {
		t.Errorf("default ansible_core %q", cur.Def.AnsibleCore)
	}
	if len(cur.Def.Collections) != 13 || len(old.Def.Collections) != 12 {
		t.Errorf("collections: default %d, 2-16 %d", len(cur.Def.Collections), len(old.Def.Collections))
	}
	if old.Def.Collections["community.general"].Version != "11.4.9" || cur.Def.Collections["community.general"].Version != "13.4.0" {
		t.Errorf("community.general: 2-16 %+v, default %+v", old.Def.Collections["community.general"], cur.Def.Collections["community.general"])
	}
	if !slices.Equal(old.Def.System.Exclude, []string{"python3", "python3-devel", "python3-rpm"}) || len(cur.Def.System.Exclude) != 0 {
		t.Errorf("system.exclude: 2-16 %v, default %v", old.Def.System.Exclude, cur.Def.System.Exclude)
	}
	if v, ok := old.Def.Python.Packages["proxmoxer"]; !ok || v != ">=2.3" {
		t.Errorf("2-16 python.packages proxmoxer %q %v", v, ok)
	}
	// What both files share is written once, at the top level.
	if _, ok := f.Shared.Collections["amazon.aws"]; !ok || len(f.Shared.Python.Packages) != 15 || len(f.Shared.System.Compile) != 8 {
		t.Errorf("not hoisted:\n%s", yml)
	}
	if _, ok := f.Variants["default"].Collections["amazon.aws"]; ok || f.Variants["default"].Python != nil {
		t.Errorf("shared values left in the variant:\n%s", yml)
	}
	// One warning per kind of problem.
	seen := map[string]bool{}
	for _, w := range rep.Warnings {
		kind, _, _ := strings.Cut(w, ": append")
		if seen[kind] {
			t.Errorf("repeated warning %q", w)
		}
		seen[kind] = true
	}
	if len(rep.Warnings) > 6 {
		t.Errorf("%d warnings: %v", len(rep.Warnings), rep.Warnings)
	}
	if !hasWarning(rep, "steps copied verbatim, review them: prepend-base-1") {
		t.Errorf("no review step warning: %v", rep.Warnings)
	}
	if !strings.Contains(string(yml), "# Import warnings:") {
		t.Error("no warnings comment")
	}
}

func TestImportSubstitutesAndKeepsCopyLinesAsRawSteps(t *testing.T) {
	yml, rep, err := Convert("../../examples/ascender/ansible-builder")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := spec.Parse(yml)
	old, _ := f.Merged("2-16")
	s, _, _ := strings.Cut(string(yml), "# Import warnings:")
	if strings.Contains(s, "$PKGMGR") || strings.Contains(s, "$PYCMD") {
		t.Errorf("variables left in the output")
	}
	if !strings.Contains(s, "microdnf update -y") || !strings.Contains(s, "/usr/bin/python3.11 -m pip install -U pip") {
		t.Errorf("substitution missing:\n%s", s)
	}
	if len(old.Def.Files) != 0 {
		t.Errorf("COPY lines must stay raw steps, got files %+v", old.Def.Files)
	}
	for _, want := range []string{
		"COPY --chmod=644 _build/configs/hashicorp.repo /etc/yum.repos.d/hashicorp.repo",
		"_build/configs/ascender.sudoers",
		"COPY --from=quay.io/ansible/receptor:v1.6.8",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("%q was not kept as a raw step:\n%s", want, s)
		}
	}
	if !hasWarning(rep, "steps that use _build/, which shale's build context does not have; make each a files entry: append-base-3, append-final-2") {
		t.Errorf("no _build warning: %v", rep.Warnings)
	}
	if !hasWarning(rep, "not imported: additional_build_steps.append_galaxy") {
		t.Errorf("no append_galaxy warning: %v", rep.Warnings)
	}
	// ansible-builder runs append_final after Python packages and
	// collections, prepend_final before anything is installed.
	for _, st := range old.Def.Steps {
		want := map[string]string{"prepend-final": "base", "append-final": "collections"}[st.ID[:strings.LastIndex(st.ID, "-")]]
		if want != "" && st.At != want {
			t.Errorf("step %s at %s, want %s", st.ID, st.At, want)
		}
	}
	if !hasWarning(rep, "steps that run pip install: list the packages under python.packages instead") {
		t.Errorf("no pip warning: %v", rep.Warnings)
	}
}

func TestImportSingleFileHasNoVariants(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "execution-environment.yml", `version: 3
images:
  base_image:
    name: rockylinux/rockylinux:9
dependencies:
  ansible_core:
    package_pip: ansible-core>=2.16,<2.17
  python:
    - requests
    - boto3>=1.2
additional_build_files:
  - src: unused.txt
    dest: configs
`)
	yml, rep, err := Convert(dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse(yml)
	if err != nil {
		t.Fatalf("%v\n%s", err, yml)
	}
	if len(f.Variants) != 0 || f.Shared.AnsibleCore != ">=2.16,<2.17" || f.Shared.Python.Packages["boto3"] != ">=1.2" {
		t.Errorf("parsed %+v\n%s", f, yml)
	}
	if !hasWarning(rep, "additional_build_files not imported") {
		t.Errorf("build files not reported: %v", rep.Warnings)
	}
}

func TestImportRejectsOldSchemaAndEmptyDir(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := Convert(dir); err == nil || !strings.Contains(err.Error(), "no execution-environment") {
		t.Errorf("empty dir: %v", err)
	}
	write(t, dir, "execution-environment.yml", "version: 1\n")
	if _, _, err := Convert(dir); err == nil || !strings.Contains(err.Error(), "version 1") {
		t.Errorf("v1: %v", err)
	}
}

func hasWarning(r *Report, sub string) bool {
	for _, w := range r.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
