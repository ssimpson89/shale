package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
)

func newAddCmd(g *globalFlags) *cobra.Command {
	var variant string
	var kind kindFlags
	cmd := &cobra.Command{
		Use:   "add <name>[@version]...",
		Short: "Add collections, Python packages or system packages to shale.yml",
		Long: "Add collections, Python packages or system packages to shale.yml, then update\n" +
			"shale.lock. Both files are written only when versions resolve.\n\n" +
			"  shale add community.general                 a collection (namespace.name)\n" +
			"  shale add community.general@\">=13,<14\"      with a version range\n" +
			"  shale add boto3 --python                    a Python package\n" +
			"  shale add sshpass --system                  an rpm\n\n" +
			"Entries go in the shared section by default. Use --variant NAME to add to\n" +
			"one variant. Adding an excluded name without a range restores inheritance.\n\n" +
			"With no version, a collection gets a range starting at its newest release\n" +
			"that works with the variant's ansible-core (for example >=13.4.0,<14). A\n" +
			"Python package gets no constraint.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entries, err := kind.entries(args, true)
			if err != nil {
				return err
			}
			ws, err := openWorkspace(g)
			if err != nil {
				return err
			}
			unlock, err := exclusive(ws)
			if err != nil {
				return err
			}
			defer unlock()
			s, err := appSettings(cmd, "")
			if err != nil {
				return err
			}
			ch, err := app.Add(cmd.Context(), ws, s, entries, variant)
			if err != nil {
				return failed(err)
			}
			printEdit(cmd, ws, ch)
			if kind.system {
				fmt.Fprintln(cmd.OutOrStdout(), "rpm names are checked at build time, not now.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&variant, "variant", "", "add under this variant")
	kind.register(cmd)
	return cmd
}
