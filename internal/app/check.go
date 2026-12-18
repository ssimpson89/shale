package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

// CheckStep is one check and what it found.
type CheckStep struct {
	Name     string
	Findings []spec.Finding
}

// CheckSteps runs each check separately. shale.yml itself was validated when the
// workspace was opened, so it is listed as passed. Then: the files shale.yml
// names, and whether shale.lock is current. It reads files only.
func CheckSteps(ws *Workspace) []CheckStep {
	var fs []spec.Finding
	if ws.Lock == nil {
		fs = append(fs, spec.Finding{Message: "shale.lock does not exist yet; run shale check --fix to create it"})
	} else {
		for _, s := range lock.Stale(ws.File, ws.Lock) {
			fs = append(fs, spec.Finding{Message: s.Message() + "; run shale check --fix to update it"})
		}
	}
	return []CheckStep{
		{"shale.yml", nil},
		{"files", missingFiles(ws.Dir, ws.File)},
		{"shale.lock", fs},
	}
}

// missingFiles reports each files[].src and system.repos.*.file that does not
// exist relative to dir, for the shared definition and every variant.
func missingFiles(dir string, f *spec.File) []spec.Finding {
	var out []spec.Finding
	missing := func(path, rel string) {
		if rel == "" {
			return
		}
		if !filepath.IsAbs(rel) {
			rel = filepath.Join(dir, rel)
		}
		if _, err := os.Stat(rel); err != nil {
			out = append(out, spec.Finding{Path: path, Message: fmt.Sprintf("file %s does not exist", rel)})
		}
	}
	scan := func(prefix string, d spec.Definition) {
		for i, e := range d.Files {
			missing(fmt.Sprintf("%sfiles[%d].src", prefix, i), e.Src)
		}
		if d.System != nil {
			names := make([]string, 0, len(d.System.Repos))
			for n := range d.System.Repos {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				missing(prefix+"system.repos."+n+".file", d.System.Repos[n].File)
			}
		}
	}
	scan("", f.Shared)
	for _, name := range f.VariantOrder {
		scan("variants."+name+".", f.Variants[name].Definition)
	}
	return out
}
