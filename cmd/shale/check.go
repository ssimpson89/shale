package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/resolve"
)

// printCheck writes each check step and its findings as plain text and
// reports whether any step failed.
func printCheck(out io.Writer, steps []app.CheckStep) bool {
	bad := false
	for _, st := range steps {
		ok := len(st.Findings) == 0
		bad = bad || !ok
		fmt.Fprintln(out, okFail(ok)+st.Name)
		for _, f := range st.Findings {
			if f.Path == "" {
				fmt.Fprintf(out, "      %s\n", f.Message)
			} else {
				fmt.Fprintf(out, "      %s: %s\n", f.Path, f.Message)
			}
		}
	}
	return bad
}

func newCheckCmd(g *globalFlags) *cobra.Command {
	var fix bool
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check shale.yml and shale.lock; --fix rewrites a stale shale.lock",
		Long: "The \"did I break it?\" command after editing shale.yml by hand. It checks that\n" +
			"shale.yml is valid, that the files it names exist, and that shale.lock matches it.\n" +
			"It reads files only. Exits 1 on any error.\n\n" +
			"With --fix, a missing or stale shale.lock is resolved again and written first\n" +
			"(this uses the network, not a container engine).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := openWorkspace(g)
			if err != nil {
				return err
			}
			if fix && len(lock.Stale(ws.File, ws.Lock)) > 0 {
				unlock, err := exclusive(ws)
				if err != nil {
					return err
				}
				defer unlock()
				s, err := appSettings(cmd, "")
				if err != nil {
					return err
				}
				res, err := app.UpdateLock(cmd.Context(), ws, s, resolve.Options{}, false)
				if err != nil {
					return failed(err)
				}
				reportLock(cmd, ws, res, true)
			}
			if printCheck(cmd.OutOrStdout(), app.CheckSteps(ws)) {
				return &exitError{code: exitFailed}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "resolve versions again and rewrite shale.lock when it is missing or stale")
	return cmd
}
