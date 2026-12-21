package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/aymanbagabas/go-udiff"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
	"go.yaml.in/yaml/v4"
)

// Change is what an edit did: the unified diff of shale.yml and what moved in
// shale.lock.
type Change struct {
	Diff string
	Lock *LockResult
}

func join(prefix []string, rest ...string) []string {
	return append(slices.Clone(prefix), rest...)
}

// editor applies edits to a copy of the workspace's shale.yml text. Nothing
// reaches the workspace or the disk until finish succeeds.
type editor struct {
	ws   *Workspace
	text []byte
}

func newEditor(ws *Workspace) *editor { return &editor{ws: ws, text: slices.Clone(ws.Text)} }

// edit applies one operation to the text; on error the text is unchanged.
func (e *editor) edit(op func(root *yaml.Node) error) error {
	out, err := spec.Edit(e.text, op)
	if err == nil {
		e.text = out
	}
	return err
}

// at is the node at path in the current text, or nil.
func (e *editor) at(path []string) *yaml.Node {
	root, err := spec.Root(e.text)
	if err != nil {
		return nil
	}
	return spec.Lookup(root, path)
}

func (e *editor) hasItem(path []string, name string) bool {
	n := e.at(path)
	return n != nil && spec.HasItem(n, name)
}

func (e *editor) setScalar(path []string, value string, null bool) error {
	return e.edit(func(r *yaml.Node) error { return spec.Set(r, path, value, null) })
}

func (e *editor) appendList(path []string, item string) error {
	return e.edit(func(r *yaml.Node) error { return spec.Append(r, path, item) })
}

// finish validates the edited document, resolves shale.lock for it, and only
// when both work writes shale.yml and shale.lock.
func (e *editor) finish(ctx context.Context, s Settings, o resolve.Options) (*Change, error) {
	p, err := e.prepare(ctx, s, o)
	if err != nil {
		return nil, err
	}
	if err := p.Write(); err != nil {
		return nil, err
	}
	return &p.Change, nil
}

// prepare validates the edited document and resolves shale.lock for it. It
// writes nothing.
func (e *editor) prepare(ctx context.Context, s Settings, o resolve.Options) (*Preview, error) {
	ws := e.ws
	f, err := parseAndValidate(e.text)
	if err != nil {
		return nil, fmt.Errorf("edit would make shale.yml invalid, nothing written:\n%w", err)
	}
	next, lockText, res, err := resolveLock(ctx, ws, s, f, o)
	if err != nil {
		return nil, fmt.Errorf("resolving versions failed, nothing written: %w", err)
	}
	if !res.Changed {
		lockText = nil
	}
	return &Preview{
		Change:   Change{Diff: udiff.Unified("shale.yml", "shale.yml", string(ws.Text), string(e.text)), Lock: res},
		ws:       ws,
		text:     e.text,
		lockText: lockText,
		file:     f,
		lock:     next,
	}, nil
}

// Preview is a set of edits worked out but not written: what would change,
// and the files to write. Write writes them.
type Preview struct {
	Change
	ws       *Workspace
	text     []byte
	lockText []byte // nil when shale.lock does not change
	file     *spec.File
	lock     *lock.Lock
}

// File returns the proposed definition, including all pending edits.
// Callers must treat it as read-only.
func (p *Preview) File() *spec.File { return p.file }

// Write writes shale.yml and shale.lock as previewed, unless either changed on
// disk since the workspace was read.
func (p *Preview) Write() error {
	if err := p.ws.write(p.text, p.lockText); err != nil {
		return err
	}
	p.ws.File, p.ws.Lock = p.file, p.lock
	return nil
}

// Edit is one pending change for Prepare: add, edit a range or remove an entry (under
// Variant, or the shared top level when it is ""), or update names in
// shale.lock (Entry.Name; "*" for everything).
type Edit struct {
	Op      string // add, range, remove or update
	Entry   Entry
	Variant string
}

// Prepare applies edits in order to a copy of shale.yml and resolves shale.lock
// for the result, the way shale add, remove and update do one at a time. It
// writes nothing: call Write on the result.
func Prepare(ctx context.Context, ws *Workspace, s Settings, edits []Edit) (*Preview, error) {
	e := newEditor(ws)
	o := resolve.Options{PreviewOnly: s.PreviewOnly}
	for _, ed := range edits {
		switch ed.Op {
		case "add", "range", "remove":
			variant, err := scope(ws, ed.Variant)
			if err != nil {
				return nil, err
			}
			switch ed.Op {
			case "add":
				err = e.add(ctx, s, ed.Entry, variant)
			case "range":
				err = e.changeRange(ed.Entry, variant)
			case "remove":
				err = e.remove(ed.Entry, variant)
			}
			if err != nil {
				return nil, err
			}
		case "update":
			if ed.Entry.Name == "*" {
				o.RefreshSystem = true
			}
			o.Update = append(o.Update, ed.Entry.Name)
		default:
			return nil, fmt.Errorf("unknown edit %q", ed.Op)
		}
	}
	return e.prepare(ctx, s, o)
}

// writeFileAtomic writes data through a temporary file in the same directory
// and a rename, keeping the existing file's mode, so a failure leaves the old
// file as it was. shale.yml and shale.lock are both written this way.
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// hasVariants reports whether shale.yml has a variants key.
func hasVariants(ws *Workspace) bool { return len(ws.File.VariantOrder) > 0 }

// scope checks a --variant value. A file without variants has one image,
// "default", which is the shared top level, so it scopes to "".
func scope(ws *Workspace, variant string) (string, error) {
	if variant == "" {
		return "", nil
	}
	if err := ws.CheckVariant(variant); err != nil {
		return "", err
	}
	if !hasVariants(ws) {
		return "", nil
	}
	return variant, nil
}

func variantPath(name string) []string { return []string{"variants", name} }

// prefix is where in shale.yml an edit for variant lands: under the variant
// when one is named, else the shared top level (nil).
func prefix(variant string) []string {
	if variant == "" {
		return nil
	}
	return variantPath(variant)
}

// Entry is one thing to add or remove: a collection, a Python package or a
// system (rpm) package, with a version range where the kind takes one.
type Entry struct {
	Kind  string // collection, python or system; for Remove "" looks it up
	Name  string
	Range string
}

// InferKind says what a bare name is. namespace.name is a collection unless
// the caller says python or system; anything else needs one of them.
func InferKind(name string, python, system bool) (string, error) {
	switch {
	case python && system:
		return "", errors.New("--python and --system cannot be used together")
	case python:
		return "python", nil
	case system:
		return "system", nil
	case galaxy.CheckName(name) == nil:
		return "collection", nil
	}
	return "", fmt.Errorf("%q is not a collection name (namespace.name); say what it is with --python or --system", name)
}

// changeRange edits a specific declaration, preserving its source and allowing
// a blank range to lift a pin. Prepare validates and resolves the result.
func (e *editor) changeRange(en Entry, variant string) error {
	if en.Kind != "collection" && en.Kind != "python" {
		return fmt.Errorf("cannot edit a %s version range", en.Kind)
	}
	paths, err := entryPaths(en.Kind, en.Name)
	if err != nil {
		return err
	}
	path := join(prefix(variant), paths[0]...)
	node := e.at(path)
	if node == nil {
		return fmt.Errorf("%s is not declared here", en.Name)
	}
	if node.Kind == yaml.MappingNode {
		path = join(path, "version")
	}
	return e.setScalar(path, en.Range, false)
}

// Add adds collections, Python packages or system (rpm) packages to shale.yml:
// under the named variant, else at the shared top level.
func Add(ctx context.Context, ws *Workspace, s Settings, entries []Entry, variant string) (*Change, error) {
	variant, err := scope(ws, variant)
	if err != nil {
		return nil, err
	}
	e := newEditor(ws)
	for _, en := range entries {
		if err := e.add(ctx, s, en, variant); err != nil {
			return nil, err
		}
	}
	return e.finish(ctx, s, resolve.Options{})
}

func (e *editor) add(ctx context.Context, s Settings, en Entry, variant string) error {
	kind, name, rng := en.Kind, en.Name, en.Range
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, " \t") {
		return fmt.Errorf("invalid %s name %q", kind, name)
	}
	at := prefix(variant)
	if variant != "" {
		restored, err := e.clearExclusion(variant, en)
		if err != nil || (restored && rng == "") {
			return err
		}
	}
	switch kind {
	case "collection":
		if err := galaxy.CheckName(name); err != nil {
			return err
		}
		path := join(at, "collections", name)
		if e.at(path) != nil && rng == "" {
			return fmt.Errorf("%s is already in shale.yml (%s); give a version (%s@<range>) to change it", name, strings.Join(path, "."), name)
		}
		variants := []string{variant}
		if variant == "" {
			variants = e.ws.File.VariantNames()
			if hasVariants(e.ws) {
				// A shared range only has to work where it is inherited.
				variants = slices.DeleteFunc(variants, func(v string) bool {
					return e.hasItem(exclusionPath(v, kind), name) || e.at(join(variantPath(v), "collections", name)) != nil
				})
				if len(variants) == 0 {
					return fmt.Errorf("no variant inherits %s. Use --variant to change a specific entry", name)
				}
			}
		}
		// Keep an explicit source when changing a version, including when
		// the variant inherits the collection from the shared definition.
		node := e.at(path)
		if node == nil && variant != "" {
			node = e.at([]string{"collections", name})
		}
		source := ""
		if node != nil && node.Kind == yaml.MappingNode {
			if src := spec.Lookup(node, []string{"source"}); src != nil {
				source = src.Value
			}
			if source != "" && e.at(path) == nil {
				if err := e.setScalar(join(path, "source"), source, false); err != nil {
					return err
				}
			}
			path = join(path, "version")
		}
		r, err := e.collectionRange(ctx, s, name, rng, source, variants)
		if err != nil {
			return err
		}
		return e.setScalar(path, r, false)
	case "python":
		parent := join(at, "python", "packages")
		if keys := e.keysAt(parent, name, true); len(keys) > 0 {
			name = keys[0]
		}
		path := join(parent, name)
		if e.at(path) != nil && rng == "" {
			return fmt.Errorf("%s is already in shale.yml (%s); give a version (%s@<range>) to change it", name, strings.Join(path, "."), name)
		}
		return e.setScalar(path, rng, rng == "")
	case "system":
		path := join(at, "system", "runtime")
		if e.hasItem(path, name) {
			return fmt.Errorf("%s is already in shale.yml (%s)", name, strings.Join(path, "."))
		}
		return e.appendList(path, name)
	}
	return fmt.Errorf("unknown kind %q", kind)
}

// core is the variant's locked ansible-core when the lock still matches
// ansible_core, otherwise the newest release that does.
func (e *editor) core(ctx context.Context, s Settings, r *spec.Merged) (pep440.Version, error) {
	if r.Def.AnsibleCore == "" {
		return pep440.Version{}, fmt.Errorf("variant %s has no ansible_core", r.Name)
	}
	p := s.releaser(r.Def.Python.Index)
	locked, python := "", r.Def.Python.Version
	if lv := e.ws.locked(r.Name); lv != nil {
		locked, python = lv.AnsibleCore, resolve.TargetPython(r.Def, lv.BaseFacts)
	}
	v, err := resolve.AnsibleCore(ctx, p, r.Def.AnsibleCore, locked, python)
	if err != nil {
		return pep440.Version{}, err
	}
	return pep440.Parse(v)
}

// collectionRange checks name against each variant's ansible-core and returns
// the range to write: rng when given, else a same-major range from the newest
// compatible version (for several variants, from the lowest of their newest to
// the highest major).
func (e *editor) collectionRange(ctx context.Context, s Settings, name, rng, source string, variants []string) (string, error) {
	var cons *semver.Constraints
	if rng != "" {
		if err := spec.CheckCollectionRange(rng); err != nil {
			return "", fmt.Errorf("%s@%s: %w", name, rng, err)
		}
		var err error
		if cons, err = semver.NewConstraint(spec.NormalizeConstraint(rng)); err != nil {
			return "", fmt.Errorf("invalid version range %q for %s: %w", rng, name, err)
		}
	}
	var low, high *semver.Version
	for _, vn := range variants {
		r, err := e.ws.File.Merged(vn)
		if err != nil {
			return "", err
		}
		core, err := e.core(ctx, s, r)
		if err != nil {
			return "", err
		}
		_, vs, err := resolve.FindVersions(ctx, resolve.Servers(r.Def, s.galaxy), name, source)
		if errors.Is(err, galaxy.ErrNotFound) || (err == nil && len(vs) == 0) {
			var hosts []string
			for _, g := range r.Def.Galaxy.Servers {
				if source != "" && g.Name != source {
					continue
				}
				if u, err := url.Parse(g.URL); err == nil {
					hosts = append(hosts, u.Host)
				}
			}
			return "", fmt.Errorf("%s not found on %s; check the spelling (a Python package needs --python)", name, strings.Join(hosts, ", "))
		}
		if err != nil {
			return "", err
		}
		best, requires, inRange := newestCompatible(vs, core, cons)
		if best == nil {
			if inRange == 0 {
				if cons != nil {
					return "", fmt.Errorf("no version of %s satisfies %s", name, rng)
				}
				return "", fmt.Errorf("%s has no published versions", name)
			}
			return "", fmt.Errorf("%s does not work with variant %s (ansible_core %s): every release needs ansible-core %s; nothing written",
				name, vn, r.Def.AnsibleCore, requires)
		}
		if low == nil || best.LessThan(low) {
			low = best
		}
		if high == nil || best.GreaterThan(high) {
			high = best
		}
	}
	if rng != "" {
		return rng, nil
	}
	// From the oldest version any variant can take, up to but not including
	// the next major after the newest: minor and patch releases still come in
	// with shale update, a new major (which may break playbooks) does not.
	return fmt.Sprintf(">=%s,<%d", low.String(), high.Major()+1), nil
}

// newestCompatible returns the newest release version whose requires_ansible
// contains core and that satisfies cons (when set). It also returns the
// requires_ansible of the newest in-range release and how many are in range.
func newestCompatible(vs []galaxy.VersionSummary, core pep440.Version, cons *semver.Constraints) (best *semver.Version, newestRequires string, inRange int) {
	var newest *semver.Version
	for _, v := range vs {
		sv, err := semver.NewVersion(v.Version)
		if err != nil || sv.Prerelease() != "" {
			continue
		}
		if cons != nil && !cons.Check(sv) {
			continue
		}
		inRange++
		if newest == nil || sv.GreaterThan(newest) {
			newest, newestRequires = sv, v.RequiresAnsible
		}
		if resolve.RequiresAnsible(v.RequiresAnsible, core) && (best == nil || sv.GreaterThan(best)) {
			best = sv
		}
	}
	return best, newestRequires, inRange
}

// entryPaths are where shale.yml can define an entry of kind, under a definition.
// A list path ends with "" in place of the name.
func entryPaths(kind, name string) ([][]string, error) {
	switch kind {
	case "collection":
		return [][]string{{"collections", name}}, nil
	case "python":
		return [][]string{{"python", "packages", name}}, nil
	case "system":
		return [][]string{{"system", "runtime", ""}, {"system", "compile", ""}}, nil
	}
	return nil, fmt.Errorf("unknown kind %q", kind)
}

// deleteAt removes name at path under prefix, and says whether it was there.
func (e *editor) deleteAt(prefix, path []string, name string) (bool, error) {
	parent := join(prefix, path[:len(path)-1]...)
	if path[len(path)-1] == "" {
		if !e.hasItem(parent, name) {
			return false, nil
		}
		return true, e.edit(func(r *yaml.Node) error { spec.RemoveItem(r, parent, name); return nil })
	}
	keys := e.keysAt(parent, name, path[0] == "python")
	if len(keys) == 0 {
		return false, nil
	}
	return true, e.edit(func(r *yaml.Node) error {
		for _, k := range keys {
			spec.Delete(r, join(parent, k))
		}
		return nil
	})
}

// keysAt is the keys of the mapping at path that name stands for. A Python
// name stands for every spelling that normalizes as it does.
func (e *editor) keysAt(path []string, name string, python bool) []string {
	n := e.at(path)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i].Value; k == name || python && pypi.NormalizeName(k) == pypi.NormalizeName(name) {
			out = append(out, k)
		}
	}
	return out
}

func exclusionPath(variant, kind string) []string {
	if kind == "collection" {
		kind = "collections"
	}
	return join(variantPath(variant), "exclude", kind)
}

func (e *editor) excludedName(path []string, en Entry) string {
	list := e.at(path)
	if list != nil {
		for _, item := range list.Content {
			if item.Value == en.Name || en.Kind == "python" && pypi.NormalizeName(item.Value) == pypi.NormalizeName(en.Name) {
				return item.Value
			}
		}
	}
	return ""
}

func (e *editor) clearExclusion(variant string, en Entry) (bool, error) {
	path := exclusionPath(variant, en.Kind)
	name := e.excludedName(path, en)
	if name == "" {
		return false, nil
	}
	return true, e.edit(func(root *yaml.Node) error { spec.RemoveItem(root, path, name); return nil })
}

// Remove deletes explicit entries or excludes a shared entry in one variant.
func Remove(ctx context.Context, ws *Workspace, s Settings, entries []Entry, variant string) (*Change, error) {
	variant, err := scope(ws, variant)
	if err != nil {
		return nil, err
	}
	e := newEditor(ws)
	for _, en := range entries {
		if err := e.remove(en, variant); err != nil {
			return nil, err
		}
	}
	return e.finish(ctx, s, resolve.Options{})
}

// remove deletes one entry wherever shale.yml defines it, or with a variant
// (already scoped) only under that variant.
func (e *editor) remove(en Entry, variant string) error {
	ws := e.ws
	prefixes := [][]string{prefix(variant)}
	if variant == "" {
		for _, v := range ws.File.VariantOrder {
			prefixes = append(prefixes, variantPath(v))
		}
	}
	if en.Kind == "" {
		// From the text as edited so far, so an earlier pending add counts.
		f, err := spec.Parse(e.text)
		if err != nil {
			return err
		}
		if en.Kind, err = kindIn(f, en.Name); err != nil {
			return err
		}
	}
	paths, err := entryPaths(en.Kind, en.Name)
	if err != nil {
		return err
	}
	found, shared := false, false
	for _, path := range paths {
		for _, p := range prefixes {
			ok, err := e.deleteAt(p, path, en.Name)
			if err != nil {
				return err
			}
			found = found || ok
		}
		if variant != "" {
			shared = shared || e.defined(path, en.Name)
		}
	}
	switch {
	case found:
		if variant == "" {
			for _, v := range ws.File.VariantOrder {
				if _, err := e.clearExclusion(v, en); err != nil {
					return err
				}
			}
		}
		return nil
	case shared:
		path := exclusionPath(variant, en.Kind)
		if e.excludedName(path, en) != "" {
			return fmt.Errorf("%s is already excluded from %s", en.Name, variant)
		}
		return e.appendList(path, en.Name)
	case variant != "":
		return fmt.Errorf("%s is not defined for variant %s", en.Name, variant)
	}
	return fmt.Errorf("%s is not in shale.yml", en.Name)
}

// kindIn says what name is in shale.yml: a collection, a Python package or a
// system package, wherever it is defined. More than one is ambiguous.
func kindIn(f *spec.File, name string) (string, error) {
	var kinds []string
	found := func(kind string) {
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	defs := []spec.Definition{f.Shared}
	for _, v := range f.VariantOrder {
		defs = append(defs, f.Variants[v].Definition)
	}
	for _, d := range defs {
		if _, ok := d.Collections[name]; ok {
			found("collection")
		}
		if d.Python != nil {
			for p := range d.Python.Packages {
				if pypi.NormalizeName(p) == pypi.NormalizeName(name) {
					found("python")
				}
			}
		}
		if d.System != nil && (slices.ContainsFunc(d.System.Runtime, func(p spec.SystemPkg) bool { return p.Name == name }) || slices.Contains(d.System.Compile, name)) {
			found("system")
		}
	}
	switch len(kinds) {
	case 0:
		return "", fmt.Errorf("%s is not in shale.yml", name)
	case 1:
		return kinds[0], nil
	}
	return "", fmt.Errorf("%s is in shale.yml as more than one kind (%s); say which with --python or --system", name, strings.Join(kinds, ", "))
}

// defined says whether the shared section defines name at path.
func (e *editor) defined(path []string, name string) bool {
	if path[len(path)-1] == "" {
		return e.hasItem(path[:len(path)-1], name)
	}
	return len(e.keysAt(path[:len(path)-1], name, path[0] == "python")) > 0
}
