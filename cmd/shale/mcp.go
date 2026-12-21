package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

func newMCPCmd(g *globalFlags) *cobra.Command {
	var allowBuild, allowPreview bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve project checks and package information over MCP on stdio",
		Long: "Expose shale_check and shale_show for the project in --dir.\n" +
			"--allow-preview enables edit previews using the network and local cache.\n" +
			"Use --allow-build only for trusted projects. It enables shale_build,\n" +
			"which runs the project's build steps and tests with a current shale.lock.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var settings app.Settings
			if allowBuild || allowPreview {
				var err error
				settings, err = appSettings(cmd, "")
				if err != nil {
					return err
				}
			}
			server := projectServer(g.dir, settings, allowBuild, allowPreview)
			if err := server.Run(cmd.Context(), &mcp.StdioTransport{}); err != nil {
				return failed(err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&allowPreview, "allow-preview", false, "enable edit previews with network access and local caching")
	cmd.Flags().BoolVar(&allowBuild, "allow-build", false, "enable locked builds and tests for this trusted project")
	return cmd
}

type showInput struct {
	Variant string `json:"variant,omitempty" jsonschema:"Limit the overview to one variant"`
}

type overview struct {
	LockCurrent bool `json:"lockCurrent"`
	*app.Overview
}

type buildInput struct {
	Variant  string `json:"variant,omitempty" jsonschema:"Build only this variant instead of all variants"`
	Platform string `json:"platform,omitempty" jsonschema:"Listed Linux platform, defaults to this machine"`
}

// Each call reads the same directory afresh. Builds and network-backed
// previews are enabled independently.
func projectServer(dir string, settings app.Settings, allowBuild, allowPreview bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "shale", Version: version}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)}
	mcp.AddTool(server, &mcp.Tool{Name: "shale_check", Description: "Validate shale.yml, referenced files and shale.lock offline.", Annotations: readOnly},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			ws, err := app.Open(dir)
			if err != nil {
				return nil, nil, err
			}
			var out strings.Builder
			bad := printCheck(&out, app.CheckSteps(ws))
			return &mcp.CallToolResult{IsError: bad, Content: []mcp.Content{&mcp.TextContent{Text: out.String()}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "shale_show", Description: "List variants and packages. With a missing or stale lock, show configured ranges.", Annotations: readOnly},
		func(ctx context.Context, req *mcp.CallToolRequest, in showInput) (*mcp.CallToolResult, overview, error) {
			ws, err := app.Open(dir)
			if err != nil {
				return nil, overview{}, err
			}
			current := len(lock.Stale(ws.File, ws.Lock)) == 0
			if !current {
				ws.Lock = nil
			}
			o, err := app.Show(ws, in.Variant)
			return nil, overview{current, o}, err
		})
	if allowPreview {
		registerPreview(server, dir, settings)
	}
	if allowBuild {
		mcp.AddTool(server, &mcp.Tool{Name: "shale_build", Description: "Build and test local images from shale.lock. Runs project commands and writes local image tags. Never publishes."},
			func(ctx context.Context, req *mcp.CallToolRequest, in buildInput) (*mcp.CallToolResult, any, error) {
				ws, err := app.Open(dir)
				if err != nil {
					return nil, nil, err
				}
				opts := app.BuildOptions{Platform: in.Platform, Test: true}
				if in.Variant != "" {
					opts.Variants = []string{in.Variant}
				}
				if err := opts.Check(ws); err != nil {
					return nil, nil, err
				}
				unlock, err := ws.Exclusive()
				if err != nil {
					return nil, nil, err
				}
				defer unlock()
				var out strings.Builder
				bad := false
				err = app.Build(ctx, ws, settings.FreshMetadata(), opts, func(b *app.BuildOutput) {
					fmt.Fprintf(&out, "built %s (%s)\n", b.Tag, b.ImageID)
					printResults(&out, b.Checks)
					bad = bad || b.ChecksFailed()
				})
				if err != nil {
					fmt.Fprintln(&out, err)
				}
				return &mcp.CallToolResult{IsError: bad || err != nil, Content: []mcp.Content{&mcp.TextContent{Text: out.String()}}}, nil, nil
			})
	}
	return server
}
