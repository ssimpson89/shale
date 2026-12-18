package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestRealDockerBuild builds a tiny image with the installed docker engine.
// The rendered render/testdata/minimal fixture cannot be used: its digests
// are placeholders, so the engine could not pull its bases.
func TestRealDockerBuild(t *testing.T) {
	if os.Getenv("SHALE_ENGINE_TESTS") != "1" {
		t.Skip("set SHALE_ENGINE_TESTS=1 to build with the real engine")
	}
	ctx := context.Background()
	e, _, err := DetectEnv(ctx, "docker", "flag", Env{})
	if err != nil {
		t.Skipf("docker is not usable: %v", err)
	}
	dir := t.TempDir()
	cf := "FROM busybox:1.37 AS build\nRUN echo ok > /ok\n\nFROM busybox:1.37\nCOPY --from=build /ok /ok\nLABEL shale-test=1\nUSER 1000\nCMD [\"cat\", \"/ok\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(cf), 0o644); err != nil {
		t.Fatal(err)
	}
	tag := "localhost/shale/enginetest:native"
	id, err := e.Build(ctx, BuildRequest{
		ContextDir: dir, Containerfile: filepath.Join(dir, "Containerfile"), Tag: tag,
		Platform: "linux/" + runtime.GOARCH,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Error("no image id")
	}
	res, err := e.Run(ctx, RunRequest{Image: tag})
	if err != nil || res.ExitCode != 0 || res.Stdout != "ok\n" {
		t.Errorf("run = %+v, %v", res, err)
	}
}
