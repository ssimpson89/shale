package app

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/ssimpson89/shale/internal/containerfile"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/spec"
)

// Table is a list result: one row per item, one column per variant where the
// section has them.
type Table struct {
	Columns []string
	Rows    [][]string
}

// SourceLine says what asked for a package in one variant.
type SourceLine struct {
	Variant string
	Name    string
	Version string
	Source  string
}

// variantsFor returns the merged variants to report on: all of them, or
// only the one named.
func variantsFor(ws *Workspace, variant string) ([]*spec.Merged, error) {
	names := ws.File.VariantNames()
	if variant != "" {
		if err := ws.CheckVariant(variant); err != nil {
			return nil, err
		}
		names = []string{variant}
	}
	var out []*spec.Merged
	for _, n := range names {
		r, err := ws.File.Merged(n)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (ws *Workspace) locked(name string) *lock.VariantLock {
	if ws.Lock == nil {
		return nil
	}
	return ws.Lock.Variants[name]
}

// section reports one section of the project, with a column per variant. Where
// the lock has a pin it shows the pin; otherwise the range from shale.yml; "-"
// where the variant does not have the item.
func section(ws *Workspace, section string, vs []*spec.Merged) (Table, error) {
	t := Table{Columns: []string{"NAME"}}
	for _, r := range vs {
		t.Columns = append(t.Columns, strings.ToUpper(r.Name))
	}
	// cells[key][variant index]; display[key] is the name shown.
	cells := map[string][]string{}
	display := map[string]string{}
	put := func(key, shown string, i int, val string) {
		if _, ok := cells[key]; !ok {
			cells[key] = make([]string, len(vs))
			display[key] = shown
		}
		cells[key][i] = val
	}
	switch section {
	case "collections":
		for i, r := range vs {
			for name, c := range r.Def.Collections {
				v := c.Version
				if v == "" {
					v = "*"
				}
				put(name, name, i, v)
			}
			if vl := ws.locked(r.Name); vl != nil {
				for _, c := range vl.Collections {
					put(c.Name, c.Name, i, c.Version)
				}
			}
		}
	case "python":
		for i, r := range vs {
			for name, spc := range r.Def.Python.Packages {
				if spc == "" {
					spc = "*"
				}
				put(pypi.NormalizeName(name), name, i, spc)
			}
			if vl := ws.locked(r.Name); vl != nil {
				// Platforms can pin different versions; the first platform in
				// sorted order stands for them.
				if keys := slices.Sorted(maps.Keys(vl.Python)); len(keys) > 0 {
					p := vl.Python[keys[0]]
					for _, pin := range append(slices.Clone(p.Wheels), p.Sdists...) {
						put(pypi.NormalizeName(pin.Name), pin.Name, i, pin.Version)
					}
				}
			}
		}
	case "system":
		for i, r := range vs {
			add := func(name, kind string) {
				if cur := cells[name]; cur != nil && cur[i] != "" {
					kind = cur[i] + "," + kind
				}
				put(name, name, i, kind)
			}
			if vl := ws.locked(r.Name); vl != nil {
				for _, p := range vl.System.Runtime {
					add(p.Name, "runtime")
				}
				for _, p := range vl.System.Compile {
					add(p.Name, "compile")
				}
				continue
			}
			for _, p := range r.Def.System.Runtime {
				add(p.Name, "runtime")
			}
			for _, p := range r.Def.System.Compile {
				add(p, "compile")
			}
		}
		// Every image gets these, whatever shale.yml says.
		for i := range vs {
			for _, p := range containerfile.Baseline {
				if cur := cells[p]; cur == nil || cur[i] == "" {
					put(p, p, i, "built-in")
				}
			}
		}
	default:
		return Table{}, fmt.Errorf("unknown section %q", section)
	}
	keys := make([]string, 0, len(cells))
	for k := range cells {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		row := []string{display[k]}
		for _, c := range cells[k] {
			if c == "" {
				c = "-"
			}
			row = append(row, c)
		}
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

// Overview is what shale show prints with no name: the variants, then every
// collection, Python package and system package with a column per variant.
type Overview struct {
	Variants Table
	Packages Table
}

// Show reports what is in each variant (or only the one named). Where the lock
// has a pin it shows the pin; otherwise the range from shale.yml; "-" where the
// variant does not have the item.
func Show(ws *Workspace, variant string) (*Overview, error) {
	vs, err := variantsFor(ws, variant)
	if err != nil {
		return nil, err
	}
	o := &Overview{Variants: Table{Columns: []string{"VARIANT", "BASE", "ANSIBLE CORE", "PLATFORMS"}}}
	for _, r := range vs {
		core := r.Def.AnsibleCore
		if vl := ws.locked(r.Name); vl != nil && vl.AnsibleCore != "" {
			core = vl.AnsibleCore
		}
		o.Variants.Rows = append(o.Variants.Rows, []string{r.Name, r.Def.Base.Image, core, strings.Join(r.Platforms, ",")})
	}
	o.Packages = Table{Columns: []string{"KIND", "NAME"}}
	for _, r := range vs {
		o.Packages.Columns = append(o.Packages.Columns, strings.ToUpper(r.Name))
	}
	for _, kind := range []string{"collections", "python", "system"} {
		t, err := section(ws, kind, vs)
		if err != nil {
			return nil, err
		}
		for _, row := range t.Rows {
			o.Packages.Rows = append(o.Packages.Rows, append([]string{kind}, row...))
		}
	}
	return o, nil
}

// Sources lists what asked for a collection, Python package or rpm called name.
// With a lock it reads the recorded sources; without one it reports shale.yml's
// own entries.
func Sources(ws *Workspace, name, variant string) ([]SourceLine, error) {
	vs, err := variantsFor(ws, variant)
	if err != nil {
		return nil, err
	}
	var out []SourceLine
	seen := map[SourceLine]bool{}
	add := func(l SourceLine) {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	py := pypi.NormalizeName(name)
	for _, r := range vs {
		vl := ws.locked(r.Name)
		if vl == nil {
			if c, ok := r.Def.Collections[name]; ok {
				add(SourceLine{r.Name, name, c.Version, "shale.yml"})
			}
			for p, v := range r.Def.Python.Packages {
				if pypi.NormalizeName(p) == py {
					add(SourceLine{r.Name, p, v, "shale.yml"})
				}
			}
			for _, p := range r.Def.System.Runtime {
				if p.Name == name {
					add(SourceLine{r.Name, name, "", "shale.yml"})
				}
			}
			for _, p := range r.Def.System.Compile {
				if p == name {
					add(SourceLine{r.Name, name, "", "shale.yml"})
				}
			}
			continue
		}
		for _, c := range vl.Collections {
			if c.Name != name {
				continue
			}
			for _, by := range c.RequiredBy {
				if by != "shale.yml" {
					by = "collection " + by
				}
				add(SourceLine{r.Name, name, c.Version, by})
			}
		}
		for _, pk := range slices.Sorted(maps.Keys(vl.Python)) {
			p := vl.Python[pk]
			for _, pin := range append(slices.Clone(p.Wheels), p.Sdists...) {
				if pypi.NormalizeName(pin.Name) != py {
					continue
				}
				if len(pin.Via) == 0 {
					add(SourceLine{r.Name, pin.Name, pin.Version, "lock"})
				}
				for _, via := range pin.Via {
					add(SourceLine{r.Name, pin.Name, pin.Version, via})
				}
			}
		}
		for _, list := range [][]lock.PackageSource{vl.System.Runtime, vl.System.Compile} {
			for _, p := range list {
				if p.Name != name {
					continue
				}
				for _, s := range p.Sources {
					add(SourceLine{r.Name, name, "", s})
				}
			}
		}
	}
	if slices.Contains(containerfile.Baseline, name) {
		for _, r := range vs {
			add(SourceLine{r.Name, name, "", "built-in (every image)"})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("nothing called %q in shale.yml or shale.lock", name)
	}
	return out, nil
}
