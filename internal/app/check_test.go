package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ssimpson89/shale/internal/spec"
)

func TestCheckStepsNeedCurrentLock(t *testing.T) {
	ws := open(t, twoVariants)
	steps := CheckSteps(ws)
	last := steps[len(steps)-1]
	if last.Name != "shale.lock" || len(last.Findings) == 0 {
		t.Fatalf("no lock must fail the last step: %+v", steps)
	}
	if steps[0].Name != "shale.yml" || len(steps[0].Findings) > 0 {
		t.Errorf("%+v", steps[0])
	}
}

func TestCheckMissingFile(t *testing.T) {
	ws := open(t, twoVariants+"files:\n  - {src: gone.txt, dest: /b}\n")
	steps := CheckSteps(ws)
	if steps[1].Name != "files" || len(steps[1].Findings) != 1 {
		t.Fatalf("%+v", steps[1])
	}
}

func TestMissingFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "there.txt"), []byte("x"), 0o644)
	f, err := spec.Parse([]byte("schema: shale/v1\nbase: {image: rockylinux/rockylinux:9}\nansible_core: '2.16'\n" + "files:\n  - {src: there.txt, dest: /a}\n  - {src: gone.txt, dest: /b}\nsystem:\n  repos:\n    r: {file: gone.repo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	fs := missingFiles(dir, f)
	if len(fs) != 2 {
		t.Fatalf("want 2 findings, got %+v", fs)
	}
}
