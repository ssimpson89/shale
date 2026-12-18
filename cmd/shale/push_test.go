package main

import (
	"strings"
	"testing"
)

func TestPushExitCodes(t *testing.T) {
	f := useFakes(t)
	dir := lockedProjectYML(t, twoVariantYML())
	if code, _, errs := exec(t, "--dir", dir, "push", "nope"); code != exitUsage || !strings.Contains(errs, `unknown variant "nope"`) {
		t.Errorf("unknown variant: code %d, stderr %q", code, errs)
	}
	code, _, errs := exec(t, "--dir", dir, "push")
	if code != exitFailed || !strings.Contains(errs, "shale push needs a version") {
		t.Errorf("no version: code %d, stderr %q", code, errs)
	}
	if len(f.touched) > 0 {
		t.Errorf("touched %v before refusing", f.touched)
	}
}

func TestPushPlatformAndMergeExitCode(t *testing.T) {
	f := useFakes(t)
	dir := lockedProjectYML(t, twoVariantYML())
	code, _, errs := exec(t, "--dir", dir, "push", "--version", "1.0", "--platform", "linux/amd64", "--merge", dir)
	if code != exitFailed || !strings.Contains(errs, "--platform and --merge do not go together") {
		t.Errorf("code %d, stderr %q", code, errs)
	}
	if len(f.touched) > 0 {
		t.Errorf("touched %v before refusing", f.touched)
	}
}
