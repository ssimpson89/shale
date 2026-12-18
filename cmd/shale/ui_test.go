package main

import (
	"strings"
	"testing"
)

// go test pipes the test binary's stdout, so shale ui sees no terminal.
func TestUINeedsTerminal(t *testing.T) {
	dir := project(t, readYML)
	code, _, errOut := exec(t, "--dir", dir, "ui")
	if code != exitUsage || !strings.Contains(errOut, "shale ui needs a terminal") {
		t.Errorf("code %d stderr %q", code, errOut)
	}
}
