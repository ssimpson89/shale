package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/registry"
)

// openWorkspace opens the project in --dir. A missing shale.yml is a usage
// error (exit 2); anything else, including an invalid shale.yml, is a failure.
// Every command that reads shale.yml starts here, so an invalid file stops it
// before any network, lock or engine work.
func openWorkspace(g *globalFlags) (*app.Workspace, error) {
	ws, err := app.Open(g.dir)
	if err != nil {
		if errors.Is(err, app.ErrNoProject) {
			return nil, &exitError{code: exitUsage, err: err}
		}
		return nil, failed(err)
	}
	return ws, nil
}

// readWorkspace is openWorkspace without the shale.lock check, for shale show.
func readWorkspace(g *globalFlags) (*app.Workspace, error) {
	ws, err := app.Read(g.dir)
	if err != nil {
		if errors.Is(err, app.ErrNoProject) {
			return nil, &exitError{code: exitUsage, err: err}
		}
		return nil, failed(err)
	}
	return ws, nil
}

// exclusive takes the project lock for a command that writes; release it
// with the returned func.
func exclusive(ws *app.Workspace) (func(), error) {
	unlock, err := ws.Exclusive()
	if err != nil {
		return nil, failed(err)
	}
	return unlock, nil
}

// settingsHook, when set (tests only), adjusts the settings every command
// uses, to swap the network and the engine for fakes.
var settingsHook func(*app.Settings)

// appSettings reads the environment. engineFlag is the --engine value of the
// command, empty when it has none; the engine is that, else SHALE_ENGINE, else
// auto. Progress goes to stderr.
func appSettings(cmd *cobra.Command, engineFlag string) (app.Settings, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return app.Settings{}, failed(fmt.Errorf("find the cache directory: %w", err))
	}
	mirrors, err := registry.ParseMirrors(os.Getenv("SHALE_REGISTRY_MIRRORS"))
	if err != nil {
		return app.Settings{}, failed(err)
	}
	s := app.Settings{
		CI:            os.Getenv("CI") == "true",
		Mirrors:       mirrors,
		CacheDir:      filepath.Join(cache, "shale"),
		UVOverride:    os.Getenv("SHALE_UV"),
		Engine:        "auto",
		EngineSource:  "auto",
		DockerHost:    os.Getenv("DOCKER_HOST"),
		ContainerHost: os.Getenv("CONTAINER_HOST"),
		Progress:      cmd.ErrOrStderr(),
		Getenv:        os.Getenv,
	}
	switch {
	case engineFlag != "":
		s.Engine, s.EngineSource = engineFlag, "flag"
	case os.Getenv("SHALE_ENGINE") != "":
		s.Engine, s.EngineSource = os.Getenv("SHALE_ENGINE"), "env"
	}
	if settingsHook != nil {
		settingsHook(&s)
	}
	return s.FreshMetadata(), nil
}

// printTable writes t as columns three spaces apart.
func printTable(w io.Writer, t app.Table) {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	for _, row := range append([][]string{t.Columns}, t.Rows...) {
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	tw.Flush()
}

// okFail is the label check and build print in front of each step.
func okFail(ok bool) string {
	if ok {
		return "ok    "
	}
	return "fail  "
}

// printLines writes each line on its own line.
func printLines(w io.Writer, lines []string) {
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
}

// reportLock prints what refreshing shale.lock changed. With bump (check and
// build), when shale.yml has a version: and shale.lock existed before, a changed
// shale.lock is a different image, so it warns to bump version:.
func reportLock(cmd *cobra.Command, ws *app.Workspace, res *app.LockResult, bump bool) {
	out := cmd.OutOrStdout()
	if !res.Changed {
		fmt.Fprintln(out, "shale.lock is up to date.")
		return
	}
	printLines(out, res.Summary)
	fmt.Fprintln(out, "Wrote shale.lock.")
	if bump && !res.Created && ws.File.Version != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: shale.lock changed; bump version: in shale.yml before you ship")
	}
}
