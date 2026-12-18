package main

import (
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
)

func TestShowWithoutNameTablesEveryVariant(t *testing.T) {
	dir := project(t, readYML)
	code, out, errb := exec(t, "--dir", dir, "show")
	want := "VARIANT   BASE                       ANSIBLE CORE   PLATFORMS\n" +
		"default   rockylinux/rockylinux:9    >=2.18         linux/amd64\n" +
		"legacy    rockylinux/rockylinux:9    >=2.18         linux/amd64\n" +
		"\n" +
		"KIND          NAME                DEFAULT   LEGACY\n" +
		"collections   ansible.posix       2.2.2     2.2.2\n" +
		"collections   community.proxmox   2.0.0     -\n" +
		"system        git-core            built-in  built-in\n" +
		"system        openssh-clients     built-in  built-in\n"
	if code != 0 {
		t.Fatalf("code %d err %q", code, errb)
	}
	if strings.Join(strings.Fields(out), " ") != strings.Join(strings.Fields(want), " ") {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	code, out, _ = exec(t, "--dir", dir, "show", "--variant", "legacy")
	if code != 0 || strings.Contains(out, "DEFAULT") || !strings.Contains(out, "LEGACY") {
		t.Errorf("--variant: code %d out %q", code, out)
	}
}

func TestShowWithNameSaysWhereItCameFrom(t *testing.T) {
	dir := project(t, readYML)
	code, out, errb := exec(t, "--dir", dir, "show", "ansible.posix")
	if code != 0 || !strings.Contains(out, "VARIANT") || !strings.Contains(out, "default") || !strings.Contains(out, "shale.yml") {
		t.Fatalf("code %d out %q err %q", code, out, errb)
	}
	// With a lock it says what asked for a package and the locked version.
	dir = lockedProjectYML(t, readYML)
	ws := mustOpen(t, dir)
	ws.Lock.Variants["default"].System.Runtime = []lock.PackageSource{{Name: "rsync", Sources: []string{"shale.yml", "collection ansible.posix 2.2.2"}}}
	writeLock(t, dir+"/shale.lock", ws.Lock)
	code, out, _ = exec(t, "--dir", dir, "show", "rsync")
	if code != 0 || !strings.Contains(out, "collection ansible.posix 2.2.2") {
		t.Fatalf("code %d out %q", code, out)
	}
	if code, _, errb := exec(t, "--dir", dir, "show", "nothing-here"); code != 1 || !strings.Contains(errb, `nothing called "nothing-here" in shale.yml or shale.lock`) {
		t.Errorf("unknown name: code %d err %q", code, errb)
	}
}

func TestHelpHidesCompletionAndUpdateIsPlain(t *testing.T) {
	if code, out, _ := exec(t, "--help"); code != 0 || strings.Contains(out, "completion") {
		t.Errorf("code %d, help lists completion:\n%s", code, out)
	}
	if code, _, _ := exec(t, "completion"); code == 0 {
		t.Error("completion command exists")
	}
	_, out, _ := exec(t, "update", "--help")
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 90 {
			t.Errorf("long help line: %q", line)
		}
	}
}

func TestShowWarnsAboutAMissingOrStaleLock(t *testing.T) {
	dir := project(t, readYML)
	if _, _, errb := exec(t, "--dir", dir, "show"); !strings.Contains(errb, "warning: there is no shale.lock") {
		t.Errorf("no lock: %q", errb)
	}
	dir = lockedProject(t)
	if _, _, errb := exec(t, "--dir", dir, "show"); errb != "" {
		t.Errorf("fresh lock: %q", errb)
	}
}
