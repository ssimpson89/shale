package spec

import (
	"fmt"
	"maps"
	"slices"

	"github.com/ssimpson89/shale/internal/pypi"
)

func (x Exclusions) apply(d *Definition) {
	for _, name := range x.Collections {
		delete(d.Collections, name)
	}
	if d.Python != nil && len(x.Python) > 0 {
		maps.DeleteFunc(d.Python.Packages, func(name, _ string) bool {
			return slices.ContainsFunc(x.Python, func(n string) bool { return pypi.NormalizeName(n) == pypi.NormalizeName(name) })
		})
	}
	if d.System != nil && len(x.System) > 0 {
		d.System.Runtime = slices.DeleteFunc(d.System.Runtime, func(p SystemPkg) bool { return slices.Contains(x.System, p.Name) })
		d.System.Compile = slices.DeleteFunc(d.System.Compile, func(p string) bool { return slices.Contains(x.System, p) })
	}
}

// Validate against the written definitions, before applying defaults.
func (v *validator) exclusions(prefix string, shared Definition, variant *Variant) {
	check := func(kind string, names []string, has func(Definition, string) bool) {
		seen := map[string]bool{}
		for i, name := range names {
			path := fmt.Sprintf("%s%s[%d]", prefix, kind, i)
			key := name
			if kind == "python" {
				key = pypi.NormalizeName(name)
			}
			v.unique(seen, path, key)
			if !has(shared, key) {
				v.errf(path, "%q is not a shared %s entry", name, kind)
			} else if has(variant.Definition, key) {
				v.errf(path, "%q is also defined in this variant", name)
			}
		}
	}
	x := variant.Exclude
	check("collections", x.Collections, func(d Definition, n string) bool { _, ok := d.Collections[n]; return ok })
	check("python", x.Python, func(d Definition, n string) bool {
		if d.Python != nil {
			for p := range d.Python.Packages {
				if pypi.NormalizeName(p) == n {
					return true
				}
			}
		}
		return false
	})
	check("system", x.System, func(d Definition, n string) bool {
		return d.System != nil && (slices.Contains(d.System.Compile, n) || slices.ContainsFunc(d.System.Runtime, func(p SystemPkg) bool { return p.Name == n }))
	})
}
