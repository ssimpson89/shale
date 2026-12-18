package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

func newShowCmd(g *globalFlags) *cobra.Command {
	var variant string
	cmd := &cobra.Command{
		Use:   "show [name]",
		Short: "Show what is in each variant, or where one thing came from",
		Long: "With no name, print the variants and every collection, Python package and\n" +
			"system package, one column per variant. Where shale.lock has a version it is\n" +
			"shown; otherwise the range from shale.yml; - where a variant does not have it.\n\n" +
			"With the name of a collection, Python package or rpm, print what asked for\n" +
			"it in each variant and the version it was locked at.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := readWorkspace(g)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			// show only reads, so a lock shale.yml rules out is a warning here.
			bad := lock.Verify(ws.File, ws.Lock)
			switch st := lock.Stale(ws.File, ws.Lock); {
			case bad != nil:
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\nShowing shale.yml's ranges instead of shale.lock.\n", bad)
				ws.Lock = nil
			case ws.Lock == nil:
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: there is no shale.lock, so versions are shale.yml's ranges; run shale check --fix")
			case len(st) > 0:
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: shale.lock %s, so it may not show what a build would use; run shale check --fix\n", st[0].Message())
			}
			if len(args) == 0 {
				o, err := app.Show(ws, variant)
				if err != nil {
					return failed(err)
				}
				printTable(out, o.Variants)
				fmt.Fprintln(out)
				printTable(out, o.Packages)
				return nil
			}
			lines, err := app.Sources(ws, args[0], variant)
			if err != nil {
				return failed(err)
			}
			t := app.Table{Columns: []string{"VARIANT", "NAME", "VERSION", "SOURCE"}}
			for _, l := range lines {
				v := l.Version
				if v == "" {
					v = "-"
				}
				t.Rows = append(t.Rows, []string{l.Variant, l.Name, v, l.Source})
			}
			printTable(out, t)
			return nil
		},
	}
	cmd.Flags().StringVar(&variant, "variant", "", "limit to this variant")
	return cmd
}
