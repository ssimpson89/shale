package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
)

// printResults writes one line per check: "ok    <name>" or
// "fail  <name>: <detail>".
func printResults(w io.Writer, rs []app.CheckResult) {
	for _, r := range rs {
		if r.OK {
			fmt.Fprintln(w, okFail(true)+r.Name)
		} else {
			fmt.Fprintln(w, okFail(false)+r.Name+": "+r.Detail)
		}
	}
}

// printSummary lists, after building several variants, what was built, what
// failed and what never ran, and the command that builds the rest again.
func printSummary(w io.Writer, variants []string, platform, version string, built, testsFailed []string, err error) {
	var bad *app.BuildError
	failedOne := ""
	if errors.As(err, &bad) {
		failedOne = bad.Variant
	}
	fmt.Fprintf(w, "summary for %s:\n", platform)
	var retry []string
	for _, v := range variants {
		state := "not run"
		switch {
		case slices.Contains(testsFailed, v):
			state = "tests failed"
		case slices.Contains(built, v):
			state = "built"
		case v == failedOne:
			state = "failed"
		}
		fmt.Fprintf(w, "  %-13s %s\n", state, v)
		if state != "built" {
			retry = append(retry, v)
		}
	}
	if len(retry) > 0 {
		fmt.Fprintf(w, "retry: %s\n", app.BuildCommand(retry, platform, version))
	}
}

func newBuildCmd(g *globalFlags) *cobra.Command {
	var platform, engine, version string
	var noTest, locked bool
	cmd := &cobra.Command{
		Use:   "build [variant...]",
		Short: "Build images and test them",
		Long: `Build images with docker or podman (or buildah on Linux) and test them.

With no variant named, shale builds every variant. It builds them for this
machine's platform only, when platforms: lists it, and then prints the
command for each platform it skipped (build those in CI on that
architecture). --platform builds that platform instead, emulated when it is
not this machine's, which is slower. shale prints which engine it picked.

The first failed build stops shale build. With several variants it ends with
what was built, what failed and what did not run, and the command to retry.

If shale.yml changed since shale.lock was written, shale picks versions again first
and prints what moved. With --locked, or when CI=true, a stale shale.lock is an
error instead.

Images are tagged <image>:<version> for the variant called default and
<image>:<version>-<variant> for the others, from image: and version: in
shale.yml (--version overrides it). Without version: the tag is dev; without
image: the name is localhost/shale/<project directory>. A platform built under
emulation gets -<arch> added, so each platform has its own local tag. The
Containerfile stays in .shale/build/<variant>/<arch>/.

After each build shale tests that ansible and ansible-runner start, that every
collection is installed, and that the commands under test: pass. --no-test
skips this. Exit code 0 means everything shale build tried worked; 1 means a
build or a test failed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := openWorkspace(g)
			if err != nil {
				return err
			}
			opts := app.BuildOptions{Variants: args, Platform: platform, Version: version, Test: !noTest}
			if err := opts.Check(ws); err != nil {
				return &exitError{code: exitUsage, err: err}
			}
			unlock, err := exclusive(ws)
			if err != nil {
				return err
			}
			defer unlock()
			s, err := appSettings(cmd, engine)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			res, err := app.RefreshLock(cmd.Context(), ws, s, locked || os.Getenv("CI") == "true")
			if err != nil {
				return failed(err)
			}
			if res != nil {
				fmt.Fprintln(out, "shale.lock was out of date:")
				reportLock(cmd, ws, res, true)
			}
			variants, plat, skipped := opts.Plan(ws)
			if plat == "" {
				fmt.Fprintf(out, "This machine is %s, which platforms: does not list, so nothing was built.\n", app.NativePlatform())
			}
			var built, testsFailed []string
			err = app.Build(cmd.Context(), ws, s, opts, func(b *app.BuildOutput) {
				fmt.Fprintf(out, "built %s (%s)\n", b.Tag, b.ImageID)
				printResults(out, b.Checks)
				built = append(built, b.Variant)
				if b.ChecksFailed() {
					testsFailed = append(testsFailed, b.Variant)
				}
			})
			if len(variants) > 1 && !errors.Is(err, context.Canceled) {
				printSummary(out, variants, plat, opts.Version, built, testsFailed, err)
			}
			for _, p := range skipped {
				fmt.Fprintf(out, "skipped %s, which is not this machine's platform: build it with\n  %s\nor in CI on a %s machine.\n", p, app.BuildCommand(opts.Variants, p, opts.Version), p)
			}
			if err != nil {
				return failed(err)
			}
			if len(testsFailed) > 0 {
				return failed(errors.New("image tests failed"))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&platform, "platform", "", "build this platform instead of this machine's, for example linux/amd64")
	f.StringVar(&version, "version", "", "image version, instead of version: in shale.yml (for example a git tag in CI)")
	f.BoolVar(&noTest, "no-test", false, "skip the image tests")
	f.BoolVar(&locked, "locked", false, "fail when shale.lock is out of date instead of refreshing it (default when CI=true)")
	f.StringVar(&engine, "engine", "", "container engine: auto, docker, podman or buildah (Linux)")
	return cmd
}
