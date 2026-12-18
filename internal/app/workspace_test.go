package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/spec"
)

func TestOpenWithoutShaleYml(t *testing.T) {
	dir := t.TempDir()
	_, err := Open(dir)
	if !errors.Is(err, ErrNoProject) {
		t.Fatalf("want ErrNoProject, got %v", err)
	}
	want := "no shale.yml in " + dir + " (run shale init, or shale init --from ansible-builder)"
	if err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
}

const minimal = "schema: shale/v1\nbase: {image: rockylinux/rockylinux:9}\nansible_core: '>=2.16'\n"

func TestOpenReadsFileDocAndLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(minimal), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ws.File == nil || len(ws.Text) == 0 || ws.Lock != nil || ws.Dir != dir {
		t.Fatalf("workspace %+v", ws)
	}
}

func TestOpenRejectsBadShaleYml(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "shale.yml"), []byte("schema: shale/v1\nbogus: 1\n"), 0o644)
	_, err := Open(dir)
	if err == nil || errors.Is(err, ErrNoProject) || !strings.Contains(err.Error(), "shale.yml") {
		t.Fatalf("got %v", err)
	}
}

func TestOpenReportsEveryProblemWithItsLine(t *testing.T) {
	dir := t.TempDir()
	yml := "schema: shale/v1\nbase: {image: x}\nansible_core: \">=2.16\"\ncollections:\n  posix: \"1.0\"\n  ansible.posix: \"1.0\"\nvariants:\n  default: {}\n  legacy:\n    ansible_core: \"nope\"\n"
	os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(yml), 0o644)
	_, err := Open(dir)
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %T %v", err, err)
	}
	want := []string{
		`shale.yml:5: collections.posix: write collections as namespace.name, for example ansible.posix`,
		"shale.yml:10: variants.legacy.ansible_core: not a valid version range",
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("missing %q in\n%s", w, err)
		}
	}
}

func TestOpenParseErrorHasOneLinePrefix(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "shale.yml"), []byte("schema: shale/v1\nbogus: 1\n"), 0o644)
	_, err := Open(dir)
	if err == nil || err.Error() != `shale.yml:2: bogus: unknown key` {
		t.Fatalf("got %v", err)
	}
}
