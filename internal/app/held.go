package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// Held lists the newer releases that shale.yml's own ranges keep out, one line
// each, such as "community.general 13.4.0 available; shale.yml pins 11.4.9". It
// looks at ansible-core, the collections shale.yml names (counting only
// releases that work with the variant's ansible-core) and the Python
// packages shale.yml names. With names, only those. With several variants each
// line starts with the variant's name.
func Held(ctx context.Context, ws *Workspace, s Settings, names []string) ([]string, error) {
	wanted := func(n string) bool {
		return len(names) == 0 || slices.Contains(names, n) || slices.ContainsFunc(names, func(x string) bool { return pypi.NormalizeName(x) == pypi.NormalizeName(n) })
	}
	vnames := ws.File.VariantNames()
	merged := map[string]*spec.Merged{}
	pyNames := map[string]bool{} // "<index> <name>"
	for _, vn := range vnames {
		r, err := ws.File.Merged(vn)
		if err != nil {
			return nil, err
		}
		merged[vn] = r
		idx := r.Def.Python.Index + " "
		if wanted("ansible-core") {
			pyNames[idx+"ansible-core"] = true
		}
		for p, sp := range r.Def.Python.Packages {
			if sp != "" && wanted(p) {
				pyNames[idx+pypi.NormalizeName(p)] = true
			}
		}
	}
	releases, err := allReleases(ctx, s.releaser, slices.Sorted(maps.Keys(pyNames)))
	if err != nil {
		return nil, err
	}

	var out []string
	for _, vn := range vnames {
		r, vl := merged[vn], ws.locked(vn)
		prefix := ""
		if len(vnames) > 1 {
			prefix = vn + ": "
		}
		say := func(name, newest, written string) {
			verb := "allows"
			if w := pep440.WithOperator(written); strings.HasPrefix(w, "==") && !strings.Contains(w, ",") {
				verb = "pins"
			}
			out = append(out, fmt.Sprintf("%s%s %s available; shale.yml %s %s", prefix, name, newest, verb, written))
		}
		pyHeld := func(name, written, locked string) {
			sp, err := pep440.ParseSpecifier(written)
			if err != nil {
				return
			}
			newest, ok := pep440.Newest(releases[r.Def.Python.Index+" "+pypi.NormalizeName(name)], pep440.Specifier{})
			if !ok || newest == locked {
				return
			}
			if v, err := pep440.Parse(newest); err == nil && !sp.Contains(v) && newerThan(v, locked) {
				say(name, newest, written)
			}
		}
		if wanted("ansible-core") {
			core := ""
			if vl != nil {
				core = vl.AnsibleCore
			}
			pyHeld("ansible-core", r.Def.AnsibleCore, core)
		}
		for _, p := range slices.Sorted(maps.Keys(r.Def.Python.Packages)) {
			if sp := r.Def.Python.Packages[p]; sp != "" && wanted(p) {
				pyHeld(p, sp, lockedPython(vl, p))
			}
		}
		if vl == nil || vl.AnsibleCore == "" {
			continue
		}
		core, err := pep440.Parse(vl.AnsibleCore)
		if err != nil {
			continue
		}
		servers := resolve.Servers(r.Def, s.galaxy)
		for _, c := range slices.Sorted(maps.Keys(r.Def.Collections)) {
			req := r.Def.Collections[c]
			if req.Version == "" || !wanted(c) {
				continue
			}
			cons, err := semver.NewConstraint(spec.NormalizeConstraint(req.Version))
			if err != nil {
				continue
			}
			_, vs, err := resolve.FindVersions(ctx, servers, c, req.Source)
			if err != nil {
				return nil, err
			}
			best, _, _ := newestCompatible(vs, core, nil)
			if best == nil || cons.Check(best) {
				continue
			}
			if lv := lockedCollection(vl, c); lv == nil || best.GreaterThan(lv) {
				say(c, best.Original(), req.Version)
			}
		}
	}
	return out, nil
}

// allReleases asks for the releases of each "<index> <name>", eight at a
// time.
func allReleases(ctx context.Context, rel func(index string) resolve.Releaser, names []string) (map[string][]string, error) {
	out := make([][]string, len(names))
	errs := make([]error, len(names))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var rs []pypi.Release
			idx, name, _ := strings.Cut(n, " ")
			rs, errs[i] = rel(idx).Releases(ctx, name)
			for _, r := range rs {
				out[i] = append(out[i], r.Version)
			}
		})
	}
	wg.Wait()
	m := map[string][]string{}
	for i, n := range names {
		if errs[i] != nil {
			_, name, _ := strings.Cut(n, " ")
			return nil, fmt.Errorf("list %s releases: %w", name, errs[i])
		}
		m[n] = out[i]
	}
	return m, nil
}

func newerThan(v pep440.Version, locked string) bool {
	l, err := pep440.Parse(locked)
	return err != nil || v.Compare(l) > 0
}

// lockedPython is name's version in the variant's lock (its first platform
// in sorted order), or "".
func lockedPython(vl *lock.VariantLock, name string) string {
	if vl == nil || len(vl.Python) == 0 {
		return ""
	}
	pl := vl.Python[slices.Sorted(maps.Keys(vl.Python))[0]]
	for _, p := range slices.Concat(pl.Wheels, pl.Sdists) {
		if pypi.NormalizeName(p.Name) == pypi.NormalizeName(name) {
			return p.Version
		}
	}
	return ""
}

func lockedCollection(vl *lock.VariantLock, name string) *semver.Version {
	for _, c := range vl.Collections {
		if c.Name == name {
			v, _ := semver.NewVersion(c.Version)
			return v
		}
	}
	return nil
}
