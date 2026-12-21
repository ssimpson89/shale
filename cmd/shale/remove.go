package main

import (
	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
)

func newRemoveCmd(g *globalFlags) *cobra.Command {
	var variant string
	var kind kindFlags
	cmd := &cobra.Command{
		Use:   "remove <name>...",
		Short: "Remove collections, Python packages or system packages from shale.yml",
		Long: "Remove entries wherever shale.yml defines them, then resolve versions into\n" +
			"shale.lock; both files are written only when that works. shale.yml says what each\n" +
			"name is; --python or --system is needed only when a name is two kinds.\n\n" +
			"With --variant, remove the local entry if present (revealing any shared\n" +
			"value). For an inherited entry, exclude it only from that variant.\n" +
			"Use add --variant with no range to restore the shared value.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entries, err := kind.entries(args, false)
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
			ch, err := app.Remove(cmd.Context(), ws, s, entries, variant)
			if err != nil {
				return failed(err)
			}
			printEdit(cmd, ws, ch)
			return nil
		},
	}
	cmd.Flags().StringVar(&variant, "variant", "", "remove for this variant only")
	kind.register(cmd)
	return cmd
}
