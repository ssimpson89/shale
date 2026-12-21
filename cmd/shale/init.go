package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/ansiblebuilder"
	"github.com/ssimpson89/shale/internal/app"
)

func newInitCmd(g *globalFlags) *cobra.Command {
	var from string
	var force, quickstart bool
	cmd := &cobra.Command{
		Use:   "init [--quickstart | --from ansible-builder [dir]]",
		Short: "Write a starter shale.yml, or convert an ansible-builder project",
		Long: "Write the simplest shale.yml: an image name and version, this machine's\n" +
			"platform, a base image, an ansible-core range and an empty collections list.\n" +
			"Use --quickstart for Rocky Linux 10 with system updates, ansible-core 2.21,\n" +
			"ansible.posix, community.general, jmespath and rsync. Both starters work offline.\n" +
			"Refuses when shale.yml already exists, unless --force.\n\n" +
			"With --from ansible-builder, read every execution-environment*.yml in dir\n" +
			"(default: the project directory) and write shale.yml next to them, or into --dir\n" +
			"when that is given. Whatever cannot be converted exactly is listed as a\n" +
			"warning, on the screen and at the end of shale.yml, and the result is validated.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if from == "" {
				if len(args) > 0 {
					return errors.New("a directory argument goes with --from ansible-builder; use --dir to choose where shale.yml is written")
				}
				return initStarter(cmd, g, quickstart, force)
			}
			if from != "ansible-builder" {
				return fmt.Errorf("unknown --from %q (only ansible-builder)", from)
			}
			src := g.dir
			if len(args) == 1 {
				src = args[0]
			}
			dst := src
			if cmd.Flag("dir").Changed {
				dst = g.dir
			}
			return initFromBuilder(cmd, src, dst, force)
		},
	}
	f := cmd.Flags()
	f.StringVar(&from, "from", "", "convert another tool's project: ansible-builder")
	f.BoolVar(&quickstart, "quickstart", false, "include common collections, their tools and system updates")
	cmd.MarkFlagsMutuallyExclusive("quickstart", "from")
	f.BoolVar(&force, "force", false, "replace an existing shale.yml")
	return cmd
}

func initStarter(cmd *cobra.Command, g *globalFlags, quickstart, force bool) error {
	starter := app.Starter
	if quickstart {
		starter = app.Quickstart
	}
	content := starter(app.NativePlatform())
	path, err := app.WriteShaleYml(g.dir, []byte(content), force)
	if err != nil {
		return failed(err)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Wrote %s.\n", path)
	if quickstart {
		fmt.Fprintln(out, "Run shale build to build and test locally.")
		fmt.Fprintln(out, "To publish, set image and version in shale.yml, then run shale build and shale push.")
		return nil
	}
	fmt.Fprintln(out, "Next: set image to your registry path, add collections with shale add <namespace.name>,")
	fmt.Fprintln(out, "then run shale build.")
	return nil
}

func initFromBuilder(cmd *cobra.Command, src, dst string, force bool) error {
	yml, rep, err := ansiblebuilder.Convert(src)
	if err != nil {
		return failed(err)
	}
	if filepath.Clean(src) != filepath.Clean(dst) {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("file paths in shale.yml are relative to %s, not %s", src, dst))
	}
	path, err := app.WriteShaleYml(dst, yml, force)
	if err != nil {
		return failed(err)
	}
	// The conversion is only a draft: say now whether shale.yml is valid.
	_, openErr := app.Open(dst)
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Wrote %s.\n", path)
	for _, w := range rep.Warnings {
		fmt.Fprintf(out, "warning: %s\n", w)
	}
	if openErr != nil {
		return failed(fmt.Errorf("the converted shale.yml is not valid:\n%w", openErr))
	}
	return nil
}
