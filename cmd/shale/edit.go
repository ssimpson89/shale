package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/ssimpson89/shale/internal/app"
)

// kindFlags say what the names given to add and remove are. With neither,
// add takes namespace.name as a collection and refuses anything else, and
// remove looks the name up in shale.yml.
type kindFlags struct{ python, system bool }

func (k *kindFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&k.python, "python", false, "the names are Python packages")
	cmd.Flags().BoolVar(&k.system, "system", false, "the names are system (rpm) packages")
}

// entries turns arguments into entries. With versions, "name@range" is
// accepted.
func (k kindFlags) entries(args []string, versions bool) ([]app.Entry, error) {
	var out []app.Entry
	for _, a := range args {
		name, rng, hasRange := strings.Cut(a, "@")
		if hasRange && (!versions || rng == "") {
			return nil, fmt.Errorf("%q: a version is name@range when adding, for example boto3@\">=1.34\"", a)
		}
		kind := ""
		if versions || k.python || k.system {
			var err error
			if kind, err = app.InferKind(name, k.python, k.system); err != nil {
				return nil, err
			}
		}
		if hasRange && kind == "system" {
			return nil, fmt.Errorf("%q: system packages take no version", a)
		}
		out = append(out, app.Entry{Kind: kind, Name: name, Range: rng})
	}
	return out, nil
}

// printEdit reports an edit: the shale.yml diff, then what moved in shale.lock.
func printEdit(cmd *cobra.Command, ws *app.Workspace, ch *app.Change) {
	fmt.Fprint(cmd.OutOrStdout(), ch.Diff)
	fmt.Fprintln(cmd.OutOrStdout(), "Wrote shale.yml.")
	reportLock(cmd, ws, ch.Lock, false)
}
