package main

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/resolve"
)

func newUpdateCmd(g *globalFlags) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "update [name...]",
		Short: "Move versions to the newest ones shale.yml allows",
		Long: "Move shale.lock to the newest versions that shale.yml allows.\n\n" +
			"With no names, everything moves: collections, Python packages, ansible-core\n" +
			"and the image digests. With names, only those move. A name is a collection,\n" +
			"a Python package, ansible-core, or base for the base image digests only.\n\n" +
			"Afterwards shale lists newer releases that shale.yml's own ranges keep out.\n" +
			"With --dry-run, shale prints what would change and writes nothing.",
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := openWorkspace(g)
			if err != nil {
				return err
			}
			if !dryRun {
				unlock, err := exclusive(ws)
				if err != nil {
					return err
				}
				defer unlock()
			}
			s, err := appSettings(cmd, "")
			if err != nil {
				return err
			}
			names := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "base" })
			o := resolve.Options{Update: names, RefreshBase: len(names) < len(args)}
			if len(args) == 0 {
				o = resolve.Options{Update: []string{"*"}, RefreshSystem: true}
			}
			res, err := app.UpdateLock(cmd.Context(), ws, s, o, dryRun)
			if err != nil {
				return failed(err)
			}
			out := cmd.OutOrStdout()
			var held []string
			if len(args) == 0 || len(names) > 0 {
				if held, err = app.Held(cmd.Context(), ws, s, names); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not look for newer releases: %v\n", err)
				}
			}
			switch {
			case !res.Changed && len(held) == 0:
				fmt.Fprintln(out, "Everything is already at the newest allowed version.")
			case dryRun:
				printLines(out, res.Summary)
				printLines(out, held)
				fmt.Fprintln(out, "Dry run: shale.lock was not written.")
			default:
				printLines(out, held)
				reportLock(cmd, ws, res, false)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print what would change and write nothing")
	return cmd
}
