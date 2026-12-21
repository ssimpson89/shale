package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/ssimpson89/shale/internal/app"
)

type previewEdit struct {
	Op      string `json:"op" jsonschema:"add (also changes a range), remove, or update"`
	Name    string `json:"name" jsonschema:"Package or collection name. For update use * for everything."`
	Kind    string `json:"kind,omitempty" jsonschema:"collection, python or system. Defaults to collection for add. Inferred for remove."`
	Range   string `json:"range,omitempty" jsonschema:"Optional version range for a collection or Python add"`
	Variant string `json:"variant,omitempty" jsonschema:"Optional variant for add or remove. An unscoped removal affects every variant."`
}

type previewInput struct {
	Edits []previewEdit `json:"edits" jsonschema:"Changes to preview together in order"`
}

type previewOutput struct {
	Diff        string   `json:"diff"`
	LockChanged bool     `json:"lockChanged"`
	Summary     []string `json:"summary"`
}

func (e previewEdit) edit() (app.Edit, error) {
	var zero app.Edit
	if strings.TrimSpace(e.Name) == "" || strings.ContainsAny(e.Name, " \t\r\n@") {
		return zero, fmt.Errorf("provide a name without whitespace or @. Use range for the version")
	}
	if e.Kind != "" && e.Kind != "collection" && e.Kind != "python" && e.Kind != "system" {
		return zero, fmt.Errorf("unknown kind %q", e.Kind)
	}
	if e.Range != "" && (e.Op != "add" || e.Kind == "system") {
		return zero, fmt.Errorf("range is only valid when adding a collection or Python package")
	}
	switch e.Op {
	case "add":
		if e.Kind == "" {
			e.Kind = "collection"
		}
	case "remove":
	case "update":
		if e.Kind != "" || e.Variant != "" {
			return zero, fmt.Errorf("update takes only a name")
		}
	default:
		return zero, fmt.Errorf("unknown operation %q", e.Op)
	}
	return app.Edit{Op: e.Op, Variant: e.Variant, Entry: app.Entry{Kind: e.Kind, Name: e.Name, Range: e.Range}}, nil
}

func registerPreview(server *mcp.Server, dir string, s app.Settings) {
	s.PreviewOnly = true // Local copy, independent of --allow-build.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "shale_preview",
		Description: "Resolve proposed changes and return the shale.yml diff and lock summary. Uses the network and local cache. Python resolution requires wheels and cannot run source builds. Leaves project files unchanged.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in previewInput) (*mcp.CallToolResult, previewOutput, error) {
		var out previewOutput
		if len(in.Edits) == 0 {
			return nil, out, fmt.Errorf("provide at least one edit")
		}
		var edits []app.Edit
		for i, e := range in.Edits {
			edit, err := e.edit()
			if err != nil {
				return nil, out, fmt.Errorf("edits[%d]: %w", i, err)
			}
			edits = append(edits, edit)
		}
		ws, err := app.Open(dir)
		if err != nil {
			return nil, out, err
		}
		p, err := app.Prepare(ctx, ws, s.FreshMetadata(), edits)
		if err != nil {
			return nil, out, err
		}
		out.Diff = p.Diff
		out.LockChanged = p.Lock.Changed
		out.Summary = append([]string{}, p.Lock.Summary...)
		return nil, out, nil
	})
}
