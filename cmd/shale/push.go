package main

import (
	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
)

func newPushCmd(g *globalFlags) *cobra.Command {
	var engine, version, platform string
	var merge []string
	var force bool
	cmd := &cobra.Command{
		Use:   "push [variant...]",
		Short: "Publish the images shale build made",
		Long: `Publish the images shale build made to the registry in image:. shale push does
not build.

For each variant (all when none is named) it pushes every platform in
platforms: by digest, then one manifest list over them, and only when all of
that worked, the tags: <version> and latest for the variant called default,
<version>-<variant> and latest-<variant> for the others. It prints each
digest and tag.

It pushes nothing when there is no version (version: in shale.yml, or
--version; dev is never pushed), image: is unset or local, shale.lock is out of
date, or a platform is not built or was built from another shale.lock, variant
or version. It prints the shale build command that fixes that.

A version tag names one image. When the registry already has the version tag
on a different image, shale push refuses: rpms are not locked, so a rebuild is
a different image. Bump the version, or pass --force to move the tag. The
same image again is fine.

With one machine per architecture (CI), push in two steps. On each machine,
after shale build, shale push --platform <os/arch> pushes that platform's images
by digest only, with no tag and no index, and writes one digest file per
variant to .shale/push/. Then one job with the shale.yml, shale.lock and all those
files runs shale push --merge <file or directory>: it needs no engine, checks
each image in the registry (platform, variant, version and shale.lock), needs
exactly one per platform, and then writes the indexes and tags as above.

Registry logins come from docker login or podman login.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := openWorkspace(g)
			if err != nil {
				return err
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
			opts := app.PushOptions{Variants: args, Version: version, Force: force, Platform: platform, Merge: merge}
			if err := app.Push(cmd.Context(), ws, s, opts, cmd.OutOrStdout()); err != nil {
				return failed(err)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&version, "version", "", "image version, instead of version: in shale.yml (as given to shale build)")
	f.BoolVar(&force, "force", false, "move a version tag that already names a different image")
	f.StringVar(&platform, "platform", "", "push only this platform by digest, no tag, and write its digest files to .shale/push/")
	f.StringArrayVar(&merge, "merge", nil, "digest file or directory of them from --platform: tag what they name (repeatable)")
	f.StringVar(&engine, "engine", "", "container engine: auto, docker, podman or buildah (Linux)")
	return cmd
}
