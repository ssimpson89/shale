package main

import (
	"errors"
	"os"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/tui"
)

func newUICmd(g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "ui",
		Short: "Browse, edit and build the project in a full-screen terminal UI",
		Long: "Open a full-screen terminal UI on the project: collections, Python packages,\n" +
			"system packages and variants with a column per variant, the problems\n" +
			"shale check finds, and builds.\n\n" +
			"s searches Galaxy, e edits a range, a adds, x removes and u updates.\n" +
			"Changes wait as pending until you press r,\n" +
			"which shows the shale.yml diff and what moves in shale.lock. Nothing is\n" +
			"written until you accept it there. b builds every variant for this machine.\n" +
			"? lists every key.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !tui.IsTerminal(os.Stdin) || !tui.IsTerminal(os.Stdout) {
				return &exitError{code: exitUsage, err: errors.New("shale ui needs a terminal; use shale show, shale check and the other commands in scripts")}
			}
			if _, err := app.Read(g.dir); errors.Is(err, app.ErrNoProject) {
				return &exitError{code: exitUsage, err: err}
			}
			s, err := appSettings(cmd, "")
			if err != nil {
				return err
			}
			if err := tui.Run(cmd.Context(), tui.Options{Dir: g.dir, Settings: s}); err != nil {
				return failed(err)
			}
			return nil
		},
	}
}
