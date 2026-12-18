package main

import (
	"os"
	"testing"
)

// TestMain clears CI, which CI services set to true and which makes shale
// build as if --locked were given. Tests that need it set it themselves.
func TestMain(m *testing.M) {
	os.Unsetenv("CI")
	os.Exit(m.Run())
}
