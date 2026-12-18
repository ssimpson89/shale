package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

func TestCheckPassesOnCurrentProject(t *testing.T) {
	dir := lockedProject(t)
	code, out, errb := exec(t, "--dir", dir, "check")
	want := "ok    shale.yml\nok    files\nok    shale.lock\n"
	if code != 0 || out != want {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
}

func TestCheckFailsWhenLockIsOldOrMissing(t *testing.T) {
	dir := project(t, readYML)
	code, out, _ := exec(t, "--dir", dir, "check")
	want := "ok    shale.yml\nok    files\nfail  shale.lock\n      shale.lock does not exist yet; run shale check --fix to create it\n"
	if code != 1 || out != want {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestCheckSaysWhyTheLockIsStale(t *testing.T) {
	dir := lockedProject(t)
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte("schema: shale/v1\nplatforms: ["+app.NativePlatform()+"]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.21\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errb := exec(t, "--dir", dir, "check")
	want := "ok    shale.yml\nok    files\nfail  shale.lock\n      does not match shale.yml for variant default (shale.yml changed since shale.lock was written); run shale check --fix to update it\n"
	if code != 1 || out != want || errb != "" {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
}

func TestCheckReportsMissingFiles(t *testing.T) {
	dir := lockedProjectYML(t, "schema: shale/v1\nbase: {image: rockylinux/rockylinux:9}\nansible_core: \">=2.18\"\nfiles:\n  - {src: gone.txt, dest: /b}\n")
	code, out, _ := exec(t, "--dir", dir, "check")
	if code != 1 || !strings.Contains(out, "fail  files") || !strings.Contains(out, "      files[0].src: file ") {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestCheckFixWritesTheLockWithoutAnEngine(t *testing.T) {
	f := useFakes(t)
	dir := project(t, readYML)
	code, out, errb := exec(t, "--dir", dir, "check", "--fix")
	if code != 0 || !strings.Contains(out, "Wrote shale.lock.\n") || !strings.HasSuffix(out, "ok    shale.lock\n") {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	if strings.Join(f.touched, ",") != "resolve" {
		t.Errorf("touched %v, want only the resolver", f.touched)
	}
	// Fresh now: --fix does nothing.
	f.touched = nil
	if code, _, _ = exec(t, "--dir", dir, "check", "--fix"); code != 0 || len(f.touched) != 0 {
		t.Errorf("second --fix: code %d, touched %v", code, f.touched)
	}
	// Without --fix nothing is resolved.
	if err := os.Remove(filepath.Join(dir, "shale.lock")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ = exec(t, "--dir", dir, "check"); code != 1 || len(f.touched) != 0 {
		t.Errorf("plain check: code %d, touched %v", code, f.touched)
	}
}

// check --fix and build warn to bump version: when they change an existing
// shale.lock; the first shale.lock and edits do not warn.
func TestLockChangeWarnsToBumpVersion(t *testing.T) {
	useFakes(t)
	const warn = "warning: shale.lock changed; bump version: in shale.yml before you ship\n"
	dir := project(t, "version: 1.0.0\n"+readYML)
	if code, _, errb := exec(t, "--dir", dir, "check", "--fix"); code != 0 || errb != "" {
		t.Fatalf("first lock: code %d err %q", code, errb)
	}
	if code, _, errb := exec(t, "--dir", dir, "add", "--python", "boto3"); code != 0 || strings.Contains(errb, "bump") {
		t.Fatalf("add: code %d err %q", code, errb)
	}
	writeLock(t, filepath.Join(dir, "shale.lock"), &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}})
	if code, _, errb := exec(t, "--dir", dir, "check", "--fix"); code != 0 || errb != warn {
		t.Fatalf("changed lock: code %d err %q", code, errb)
	}
	dir = project(t, readYML)
	writeLock(t, filepath.Join(dir, "shale.lock"), &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}})
	if _, _, errb := exec(t, "--dir", dir, "check", "--fix"); errb != "" {
		t.Errorf("no version: err %q", errb)
	}
}

// A collection URL moved to another host, or a base image swapped, is refused
// by every command, check --fix included, without touching the network.
func TestTamperedLockIsRefused(t *testing.T) {
	yml := "schema: shale/v1\nplatforms: [" + app.NativePlatform() + "]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ncollections:\n  ansible.posix: \"2.2.2\"\n"
	for name, tamper := range map[string]func(*lock.VariantLock){
		"url": func(v *lock.VariantLock) {
			v.Collections[0].URL = "https://attacker.example/ansible-posix-2.2.2.tar.gz"
		},
		"base": func(v *lock.VariantLock) { v.Base.Ref = "attacker.example/rocky:10" },
		"core": func(v *lock.VariantLock) { v.AnsibleCore = "2.19.0" },
		"image": func(v *lock.VariantLock) {
			v.Images = map[string]lock.ImageLock{"extra": {Ref: "attacker.example/x:1", Platforms: v.Base.Platforms}}
		},
	} {
		f := useFakes(t)
		dir := project(t, yml)
		l := freshLock(mustOpen(t, dir).File)
		v := l.Variants["default"]
		v.Collections = []lock.CollectionLock{{Name: "ansible.posix", Version: "2.2.2", Server: "galaxy", RequiredBy: []string{"shale.yml"},
			URL: "https://galaxy.ansible.com/api/v3/plugin/ansible/content/published/collections/artifacts/ansible-posix-2.2.2.tar.gz", SHA256: strings.Repeat("c", 64)}}
		writeLock(t, filepath.Join(dir, "shale.lock"), l)
		if code, _, errb := exec(t, "--dir", dir, "check"); code != 0 {
			t.Fatalf("%s: untampered lock: code %d %s", name, code, errb)
		}
		tamper(v)
		writeLock(t, filepath.Join(dir, "shale.lock"), l)
		for _, args := range [][]string{{"check"}, {"check", "--fix"}, {"build"}} {
			code, _, errb := exec(t, append([]string{"--dir", dir}, args...)...)
			if code != 1 || !strings.Contains(errb, "tampered with: delete it and run shale check --fix") {
				t.Errorf("%s: %v: code %d err %q", name, args, code, errb)
			}
		}
		// show only reads: it warns and shows shale.yml's view.
		code, out, errb := exec(t, "--dir", dir, "show")
		if code != 0 || !strings.Contains(errb, "tampered with") || !strings.Contains(errb, "Showing shale.yml's ranges instead of shale.lock.") || !strings.Contains(out, "ANSIBLE CORE") {
			t.Errorf("%s: show: code %d out %q err %q", name, code, out, errb)
		}
		if len(f.touched) != 0 {
			t.Errorf("%s: touched %v", name, f.touched)
		}
	}
}
