package resolve

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/ssimpson89/shale/internal/bindep"
	"github.com/ssimpson89/shale/internal/containerfile"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/spec"
)

// Deps are the services Lock talks to.
type Deps struct {
	Galaxy   func(s spec.GalaxyServer) GalaxySource
	PyPI     func(index string) *pypi.Client // the client for python.index
	Registry *registry.Client
	UV       string // path of the uv binary
	CacheDir string
	Today    func() string // YYYY-MM-DD
	Progress io.Writer     // where progress lines go; nil drops them
}

// Options says what Lock may change. Update holds names (collections,
// Python packages, ansible-core) or "*". RefreshSystem re-resolves image
// digests and sets the refresh date. RefreshBase re-resolves only the base
// image digests.
type Options struct {
	PreviewOnly   bool // resolve without executing package build backends
	Update        []string
	RefreshSystem bool
	RefreshBase   bool
}

type locker struct {
	d       Deps
	mu      sync.Mutex
	sources map[string]GalaxySource // one per server name and URL for the whole run, so variants share what it fetched
	many    bool                    // more than one variant: progress lines name theirs
}

func (l *locker) galaxy(s spec.GalaxyServer) GalaxySource {
	k := s.Name + " " + s.URL
	if l.sources[k] == nil {
		l.sources[k] = l.d.Galaxy(s)
	}
	return l.sources[k]
}

// note prints a progress line about variant, starting with the variant's
// name when there are several.
func (l *locker) note(variant, format string, args ...any) {
	if l.many {
		format = variant + ": " + format
	}
	l.say(format, args...)
}

func (l *locker) say(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.d.Progress != nil {
		fmt.Fprintf(l.d.Progress, format+"\n", args...)
	}
}

// Lock resolves every variant of f. A variant whose inputs are unchanged and
// that Options does not touch is copied from old. old may be nil. Nothing is
// written; the caller writes the result once every variant has resolved.
func Lock(ctx context.Context, f *spec.File, old *lock.Lock, d Deps, o Options) (*lock.Lock, error) {
	l := &locker{d: d, sources: map[string]GalaxySource{}, many: len(f.VariantNames()) > 1}
	out := &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}}
	if err := checkUpdateNames(f, old, o.Update); err != nil {
		return nil, err
	}
	for _, name := range f.VariantNames() {
		var ov *lock.VariantLock
		if old != nil {
			ov = old.Variants[name]
		}
		r, err := f.Merged(name)
		if err != nil {
			return nil, err
		}
		hash := lock.InputsHash(r)
		if ov != nil && ov.InputsHash == hash && !o.RefreshSystem && !o.RefreshBase && !touches(o.Update, r, ov) && locksAll(ov, r.Platforms) {
			l.note(name, "versions unchanged")
			out.Variants[name] = ov
			continue
		}
		l.note(name, "resolving versions")
		vl, err := l.variant(ctx, r, hash, ov, o)
		if err != nil {
			return nil, fmt.Errorf("variant %s: %w", name, err)
		}
		out.Variants[name] = vl
	}
	return out, nil
}

func locksAll(v *lock.VariantLock, platforms []string) bool {
	if lock.Old(v) {
		return false
	}
	for _, p := range platforms {
		if _, ok := v.Python[p]; !ok {
			return false
		}
	}
	return true
}

// touches reports whether update names something this variant resolves.
func touches(update []string, r *spec.Merged, ov *lock.VariantLock) bool {
	return slices.ContainsFunc(update, func(u string) bool { return names(u, r, ov) })
}

// names reports whether u is "*", ansible-core, or a collection or Python
// package of the variant: one shale.yml asks for, or one the old lock pinned
// (transitive collections, collection-declared and transitive packages).
func names(u string, r *spec.Merged, ov *lock.VariantLock) bool {
	if u == "*" || u == "ansible-core" {
		return true
	}
	if _, ok := r.Def.Collections[u]; ok {
		return true
	}
	n := pypi.NormalizeName(u)
	for p := range r.Def.Python.Packages {
		if pypi.NormalizeName(p) == n {
			return true
		}
	}
	if ov == nil {
		return false
	}
	for _, c := range ov.Collections {
		if c.Name == u {
			return true
		}
	}
	for _, pl := range ov.Python {
		for _, p := range pl.Pins() {
			if pypi.NormalizeName(p.Name) == n {
				return true
			}
		}
	}
	return false
}

// checkUpdateNames fails when a name matches nothing in any variant, so a
// typo is not reported as "up to date". Without an old lock nothing can be
// checked, and every variant is resolved anyway.
func checkUpdateNames(f *spec.File, old *lock.Lock, update []string) error {
	if old == nil {
		return nil
	}
	for _, u := range update {
		found := false
		for _, vn := range f.VariantNames() {
			r, err := f.Merged(vn)
			if err == nil && names(u, r, old.Variants[vn]) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("nothing to update: %q is not a collection, Python package or ansible-core in any variant", u)
		}
	}
	return nil
}

func (l *locker) variant(ctx context.Context, r *spec.Merged, hash string, ov *lock.VariantLock, o Options) (*lock.VariantLock, error) {
	def := r.Def
	vl := &lock.VariantLock{InputsHash: hash, Images: map[string]lock.ImageLock{}, Python: map[string]*lock.PythonLock{}}
	if def.Base.Image == "" {
		return nil, fmt.Errorf("base.image is not set")
	}

	// Base image, tools and copy_from images.
	refresh := o.RefreshSystem
	image := func(key, ref string) (lock.ImageLock, error) {
		if ov != nil && !refresh && !(key == "base" && o.RefreshBase) {
			var prev lock.ImageLock
			var ok bool
			if key == "base" {
				prev, ok = ov.Base, true
			} else {
				prev, ok = ov.Images[key]
			}
			if ok && prev.Ref == ref && hasPlatforms(prev, r.Platforms) {
				return prev, nil
			}
		}
		l.note(r.Name, "image %s", ref)
		return l.d.Registry.Resolve(ctx, ref, r.Platforms)
	}
	var err error
	if vl.Base, err = image("base", def.Base.Image); err != nil {
		return nil, err
	}
	facts, rel, err := l.d.Registry.BaseFacts(ctx, vl.Base, r.Platforms[0])
	if err != nil {
		return nil, err
	}
	vl.BaseFacts = facts
	if pm := facts.PackageManager; pm != "dnf" && pm != "microdnf" {
		return nil, fmt.Errorf("unsupported package manager %q (shale supports dnf and microdnf)", pm)
	}
	if def.Receptor.Version != "" {
		if vl.Images["receptor"], err = image("receptor", def.Receptor.Image+":v"+def.Receptor.Version); err != nil {
			return nil, err
		}
	}
	for _, cf := range def.CopyFrom {
		key := "copy_from:" + cf.Dest
		if vl.Images[key], err = image(key, cf.Image); err != nil {
			return nil, err
		}
	}
	switch {
	case ov != nil && !refresh && ov.RefreshDate != "":
		vl.RefreshDate = ov.RefreshDate
	default:
		vl.RefreshDate = l.d.Today()
	}

	// ansible-core, kept while it is in range and the Python version is the
	// one it was locked for.
	pyVer := TargetPython(def, vl.BaseFacts)
	locked := ""
	if ov != nil && !wants(o.Update, "ansible-core") && lockedFor(ov, pyVer) {
		locked = ov.AnsibleCore
	}
	if vl.AnsibleCore, err = AnsibleCore(ctx, l.d.PyPI(def.Python.Index), def.AnsibleCore, locked, pyVer); err != nil {
		return nil, err
	}
	core, err := pep440.Parse(vl.AnsibleCore)
	if err != nil {
		return nil, err
	}

	// Collections.
	sameCore := ov != nil && vl.AnsibleCore == ov.AnsibleCore
	if sameCore && collectionsHold(def, ov.Collections, o.Update) {
		vl.Collections = ov.Collections
	} else if vl.Collections, err = l.collections(ctx, r, ov, core, sameCore, o.Update); err != nil {
		return nil, err
	}
	for _, c := range vl.Collections {
		if err := lock.CheckCollection(c, def); err != nil {
			return nil, err
		}
	}

	// System packages.
	if vl.System, err = systemPackages(r, vl.Collections, rel); err != nil {
		return nil, err
	}

	// Python, per platform.
	reqs := PythonRequirements(r, vl.AnsibleCore, vl.Collections)
	if err := checkRequirements(reqs); err != nil {
		return nil, err
	}
	for _, plat := range r.Platforms {
		pl, err := l.python(ctx, r, vl, ov, plat, reqs, o)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", plat, err)
		}
		vl.Python[plat] = pl
	}
	return vl, nil
}

// lockedFor reports whether every Python lock of v is for pyVer.
func lockedFor(v *lock.VariantLock, pyVer string) bool {
	for _, pl := range v.Python {
		if pl.PythonVersion != pyVer {
			return false
		}
	}
	return true
}

func hasPlatforms(img lock.ImageLock, platforms []string) bool {
	for _, p := range platforms {
		if img.Platforms[p] == "" {
			return false
		}
	}
	return true
}

func wants(update []string, name string) bool {
	return slices.Contains(update, "*") || slices.Contains(update, name)
}

// collectionsHold reports whether the locked collections are what a new
// resolve would pick again, so Galaxy need not be asked: shale.yml asks for
// exactly the collections locked as asked for by shale.yml, each locked version
// is in its range and came from the server a resolve tries first, and update
// names none of them. (The caller checks that ansible-core is unchanged.) A
// resolve keeps a locked version that still qualifies.
func collectionsHold(def spec.Definition, cols []lock.CollectionLock, upd []string) bool {
	roots := 0
	for _, c := range cols {
		if wants(upd, c.Name) || !fromFirstServer(def, c) {
			return false
		}
		if slices.Contains(c.RequiredBy, rootRequirer) {
			req, ok := def.Collections[c.Name]
			if !ok {
				return false
			}
			roots++
			rng, err := semver.NewConstraint(spec.NormalizeConstraint(req.Version))
			v, verr := semver.NewVersion(c.Version)
			if err != nil || verr != nil || !rng.Check(v) {
				return false
			}
		}
	}
	return roots == len(def.Collections)
}

// fromFirstServer reports whether c came from the server a resolve tries
// first for it: the one shale.yml names for it, else the first one listed.
func fromFirstServer(def spec.Definition, c lock.CollectionLock) bool {
	if len(def.Galaxy.Servers) == 0 {
		return false
	}
	srv := def.Galaxy.Servers[0]
	if req, ok := def.Collections[c.Name]; ok && req.Source != "" {
		srv, _ = def.ServerNamed(req.Source)
	}
	return c.Server == srv.Name && srv.Serves(c.URL)
}

// collections resolves the variant's collections, keeping the old lock's
// versions where they still qualify. With sameCore, a kept version is taken
// from its cached artifact without asking Galaxy.
func (l *locker) collections(ctx context.Context, r *spec.Merged, ov *lock.VariantLock, core pep440.Version, sameCore bool, upd []string) ([]lock.CollectionLock, error) {
	def := r.Def
	servers := Servers(def, l.galaxy)
	var reqs []CollectionRequest
	for _, name := range sortedKeys(def.Collections) {
		c := def.Collections[name]
		reqs = append(reqs, CollectionRequest{Name: name, Constraint: c.Version, Source: c.Source, RequiredBy: rootRequirer})
	}
	prefer := map[string]Pin{}
	var prev map[string]lock.CollectionLock
	if ov != nil {
		prev = map[string]lock.CollectionLock{}
		pins := make([]Pin, len(ov.Collections))
		eachAtOnce(len(ov.Collections), func(i int) {
			c := ov.Collections[i]
			pins[i] = Pin{Version: c.Version}
			if sameCore && fromFirstServer(def, c) {
				if path, err := l.artifact(ctx, &c, servers); err == nil {
					if deps, err := manifestDependencies(path); err == nil {
						pins[i].Server, pins[i].Detail = c.Server, &galaxy.VersionDetail{Version: c.Version, DownloadURL: c.URL, SHA256: c.SHA256, Dependencies: deps}
					}
				}
			}
		})
		for i, c := range ov.Collections {
			prev[c.Name] = c
			if !wants(upd, c.Name) {
				prefer[c.Name] = pins[i]
			}
		}
	}
	l.note(r.Name, "collections")
	cols, err := ResolveCollections(ctx, servers, reqs, core, prefer)
	if err != nil {
		return nil, err
	}
	errs := make([]error, len(cols))
	eachAtOnce(len(cols), func(i int) {
		c := &cols[i]
		if p, ok := prev[c.Name]; ok && p.Version == c.Version && p.SHA256 == c.SHA256 {
			c.Python, c.System = p.Python, p.System
			return
		}
		deps, err := l.collectionDeps(ctx, c, servers)
		if err != nil {
			errs[i] = err
			return
		}
		src := "collection " + c.Name + " " + c.Version
		for _, line := range deps.Python {
			c.Python = append(c.Python, lock.Requirement{Line: line, Source: src})
		}
		for _, line := range deps.System {
			c.System = append(c.System, lock.Requirement{Line: line, Source: src})
		}
	})
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return cols, nil
}

func (l *locker) collectionDeps(ctx context.Context, c *lock.CollectionLock, servers []NamedSource) (collectionDeps, error) {
	l.say("download %s %s", c.Name, c.Version)
	dest, err := l.artifact(ctx, c, servers)
	if err != nil {
		return collectionDeps{}, err
	}
	deps, err := readCollectionDeps(dest)
	if err != nil {
		return collectionDeps{}, fmt.Errorf("collection %s %s: %w", c.Name, c.Version, err)
	}
	return deps, nil
}

// artifact returns the path of c's tarball in the cache, downloading it
// unless it is there with the locked checksum.
func (l *locker) artifact(ctx context.Context, c *lock.CollectionLock, servers []NamedSource) (string, error) {
	if err := galaxy.CheckName(c.Name); err != nil {
		return "", err
	}
	i := slices.IndexFunc(servers, func(s NamedSource) bool { return s.Name == c.Server })
	if i < 0 {
		return "", fmt.Errorf("collection %s: cannot download from server %s", c.Name, c.Server)
	}
	dest := containerfile.CollectionCachePath(l.d.CacheDir, c.Name, c.Version)
	return dest, servers[i].Source.Download(ctx, c.URL, c.SHA256, dest)
}

func systemPackages(r *spec.Merged, cols []lock.CollectionLock, osRelease map[string]string) (lock.SystemLock, error) {
	def := r.Def
	runtime, compile := map[string][]string{}, map[string][]string{}
	for _, p := range def.System.Runtime {
		runtime[p.Name] = append(runtime[p.Name], "shale.yml")
	}
	for _, p := range def.System.Compile {
		compile[p] = append(compile[p], "shale.yml")
	}
	if dev := def.Python.Interpreter.DevelPackage; dev != "" {
		compile[dev] = append(compile[dev], "python.interpreter")
	}
	platform := bindep.Platform(osRelease)
	for _, c := range cols {
		if len(c.System) == 0 {
			continue
		}
		var lines []string
		for _, s := range c.System {
			lines = append(lines, s.Line)
		}
		src := "collection " + c.Name + " " + c.Version
		entries, err := bindep.Parse(strings.Join(lines, "\n"), src)
		if err != nil {
			return lock.SystemLock{}, fmt.Errorf("collection %s: %w", c.Name, err)
		}
		// Runtime is bindep's default profile, which is what ansible-builder
		// installs in the final image; compile is the "compile" profile.
		for _, sel := range []struct {
			profiles []string
			into     map[string][]string
		}{{nil, runtime}, {[]string{"compile"}, compile}} {
			for _, n := range bindep.Select(entries, platform, sel.profiles) {
				if !slices.Contains(def.System.Exclude, n) {
					sel.into[n] = append(sel.into[n], src)
				}
			}
		}
	}
	return lock.SystemLock{Runtime: packageSources(runtime), Compile: packageSources(compile)}, nil
}

func packageSources(m map[string][]string) []lock.PackageSource {
	var out []lock.PackageSource
	for _, n := range sortedKeys(m) {
		srcs := slices.Clone(m[n])
		sort.Strings(srcs)
		out = append(out, lock.PackageSource{Name: n, Sources: slices.Compact(srcs)})
	}
	return out
}

// eachAtOnce calls fn for 0 to n-1, eight at a time, and waits for all.
func eachAtOnce(n int, fn func(i int)) {
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			fn(i)
		})
	}
	wg.Wait()
}

func oldPython(ov *lock.VariantLock, plat string) *lock.PythonLock {
	if ov == nil {
		return nil
	}
	return ov.Python[plat]
}

// Releaser lists the releases of a PyPI package (pypi.Client does).
type Releaser interface {
	Releases(ctx context.Context, name string) ([]pypi.Release, error)
}

// AnsibleCore returns locked while it still satisfies rng, the ansible_core
// setting from shale.yml, and otherwise the newest release that does and whose
// Requires-Python admits python (any release when python is "").
func AnsibleCore(ctx context.Context, p Releaser, rng, locked, python string) (string, error) {
	sp, err := pep440.ParseSpecifier(rng)
	if err != nil {
		return "", fmt.Errorf("ansible_core: %w", err)
	}
	if v, err := pep440.Parse(locked); err == nil && sp.Contains(v) {
		return locked, nil
	}
	releases, err := p.Releases(ctx, "ansible-core")
	if err != nil {
		return "", fmt.Errorf("list ansible-core releases: %w", err)
	}
	var all, fit []string
	needs := map[string]string{}
	for _, r := range releases {
		all = append(all, r.Version)
		needs[r.Version] = r.RequiresPython
		if admits(r.RequiresPython, python) {
			fit = append(fit, r.Version)
		}
	}
	if best, ok := pep440.Newest(fit, sp); ok {
		return best, nil
	}
	if best, ok := pep440.Newest(all, sp); ok {
		return "", fmt.Errorf("no ansible-core release in ansible_core %q supports Python %s (%s needs Python %s): change ansible_core, or python.interpreter in shale.yml", rng, python, best, needs[best])
	}
	return "", fmt.Errorf("no ansible-core release satisfies %q", rng)
}

// admits reports whether a Requires-Python allows python (major.minor).
// Either one empty or unreadable admits.
func admits(requires, python string) bool {
	sp, err := pep440.ParseSpecifier(requires)
	v, verr := pep440.Parse(python)
	return requires == "" || python == "" || err != nil || verr != nil || sp.Contains(v)
}

// TargetPython is the Python version a variant's lock is resolved for:
// python.version (which may come from the interpreter), else the base
// image's default.
func TargetPython(def spec.Definition, facts lock.BaseFacts) string {
	if def.Python.Version != "" {
		return def.Python.Version
	}
	return facts.DefaultPython
}
