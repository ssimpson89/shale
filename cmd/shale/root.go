package main

import "github.com/spf13/cobra"

// globalFlags holds the persistent flags shared by every command.
type globalFlags struct {
	dir string
}

func newRootCmd() *cobra.Command {
	g := &globalFlags{}
	root := &cobra.Command{
		Use:   "shale",
		Short: "Build Ansible execution environment images from one YAML file",
		Long: `shale builds Ansible execution environment images from one file, shale.yml.

  shale init                      write a minimal shale.yml
  shale init --quickstart         include common collections and system updates
  shale add community.general     add a collection (--python or --system for packages)
  shale check                     is shale.yml valid and shale.lock up to date? (no network)
  shale check --fix               resolve versions again and rewrite shale.lock
  shale build                     build every variant and test the images
  shale ui                        browse, edit and build interactively
  shale mcp                       serve this project over MCP on stdio
  shale push                      publish the built images to image:

shale.lock records the exact versions shale picked. add, remove, update, build and
check --fix keep it up to date. Commit it next to shale.yml.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&g.dir, "dir", ".", "project directory")
	root.AddCommand(newInitCmd(g), newAddCmd(g), newRemoveCmd(g), newUpdateCmd(g),
		newBuildCmd(g), newPushCmd(g), newShowCmd(g), newCheckCmd(g), newUICmd(g), newMCPCmd(g), newVersionCmd())
	return root
}
