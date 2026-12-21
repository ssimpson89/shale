// Package resolve turns shale.yml into the pinned inputs recorded in shale.lock.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/spec"
)

// GalaxySource is the part of a Galaxy server shale uses (galaxy.Client).
type GalaxySource interface {
	ListVersions(ctx context.Context, ns, name string) ([]galaxy.VersionSummary, error)
	GetVersion(ctx context.Context, ns, name, version string) (*galaxy.VersionDetail, error)
	Download(ctx context.Context, url, sha256, dest string) error
}

// NamedSource is a Galaxy server and the name shale.yml gives it.
type NamedSource struct {
	Name   string
	Source GalaxySource
}

// CollectionRequest asks for a collection within a version range. Source
// names the server to use; empty searches every server in order. RequiredBy
// is "shale.yml" for the user's own requests.
type CollectionRequest struct{ Name, Constraint, Source, RequiredBy string }

const rootRequirer = "shale.yml"

// maxSteps bounds the work queue so conflicting dependency ranges cannot
// loop forever.
const maxSteps = 5000

// Pin is a locked version to keep while it still qualifies. With Detail
// set (from the cached artifact) it is taken without asking Galaxy whenever
// it meets every range; the caller vouches that ansible-core is unchanged and
// that Server is where a resolve would look for it.
type Pin struct {
	Version, Server string
	Detail          *galaxy.VersionDetail
}

type picked struct {
	version string
	detail  *galaxy.VersionDetail
	server  string
}

type resolver struct {
	mu       sync.Mutex // guards home, versions and details while warm runs
	servers  []NamedSource
	core     pep440.Version
	prefer   map[string]Pin
	contrib  map[string]map[string]string // requirer -> dependency -> constraint
	source   map[string]string            // collection -> server named in shale.yml
	chosen   map[string]*picked
	home     map[string]NamedSource             // collection -> server that has it
	versions map[string][]galaxy.VersionSummary // collection -> versions on its server
	details  map[string]*galaxy.VersionDetail   // "name version" -> detail
}

// ResolveCollections picks, for every requested collection and everything it
// depends on, the newest version that satisfies every constraint seen and
// whose requires_ansible contains core. prefer names versions to keep when
// they still qualify. The result is sorted by name.
func ResolveCollections(ctx context.Context, servers []NamedSource, reqs []CollectionRequest, core pep440.Version, prefer map[string]Pin) ([]lock.CollectionLock, error) {
	r := &resolver{
		servers: servers, core: core, prefer: prefer,
		contrib: map[string]map[string]string{}, source: map[string]string{},
		chosen: map[string]*picked{}, home: map[string]NamedSource{},
		versions: map[string][]galaxy.VersionSummary{}, details: map[string]*galaxy.VersionDetail{},
	}
	var queue []string
	queued := map[string]bool{}
	push := func(n string) {
		if !queued[n] {
			queued[n] = true
			queue = append(queue, n)
		}
	}
	for _, q := range reqs {
		by := q.RequiredBy
		if by == "" {
			by = rootRequirer
		}
		if r.contrib[by] == nil {
			r.contrib[by] = map[string]string{}
		}
		if prev := r.contrib[by][q.Name]; prev != "" && q.Constraint != "" {
			r.contrib[by][q.Name] = prev + "," + q.Constraint
		} else if prev == "" {
			r.contrib[by][q.Name] = q.Constraint
		}
		if q.Source != "" {
			r.source[q.Name] = q.Source
		}
		push(q.Name)
	}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > maxSteps {
			return nil, errors.New("collection dependencies do not settle on one set of versions")
		}
		r.warm(ctx, queue)
		name := queue[0]
		queue = queue[1:]
		queued[name] = false
		cons := r.constraints(name)
		p, err := r.choose(ctx, name, cons)
		if err != nil {
			return nil, err
		}
		if cur := r.chosen[name]; cur != nil && cur.version == p.version {
			continue
		}
		detail, err := r.fetch(ctx, name, p)
		if err != nil {
			return nil, err
		}
		p.detail = detail
		old := r.contrib[name]
		r.chosen[name] = p
		r.contrib[name] = map[string]string{}
		for dep, c := range detail.Dependencies {
			r.contrib[name][dep] = c
		}
		for _, dep := range sortedKeys(old) {
			push(dep)
		}
		for _, dep := range sortedKeys(r.contrib[name]) {
			push(dep)
		}
	}
	return r.result(), nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// constraints returns every constraint any requirer has put on name.
func (r *resolver) constraints(name string) []string {
	var out []string
	for _, by := range sortedKeys(r.contrib) {
		if c, ok := r.contrib[by][name]; ok {
			out = append(out, c)
		}
	}
	return out
}

func splitName(name string) (ns, n string, err error) {
	ns, n, _ = strings.Cut(name, ".")
	return ns, n, galaxy.CheckName(name)
}

// Servers lists def's Galaxy servers in the order a collection is looked up:
// the user's come first, and the first of each name wins.
func Servers(def spec.Definition, client func(spec.GalaxyServer) GalaxySource) []NamedSource {
	var out []NamedSource
	for _, s := range def.Galaxy.Servers {
		if !slices.ContainsFunc(out, func(n NamedSource) bool { return n.Name == s.Name }) {
			out = append(out, NamedSource{Name: s.Name, Source: client(s)})
		}
	}
	return out
}

// FindVersions searches only the named source when set. Otherwise the first
// server with the collection wins.
func FindVersions(ctx context.Context, servers []NamedSource, name, source string) (NamedSource, []galaxy.VersionSummary, error) {
	if source != "" {
		i := slices.IndexFunc(servers, func(s NamedSource) bool { return s.Name == source })
		if i < 0 {
			return NamedSource{}, nil, fmt.Errorf("collection %s names the Galaxy server %q, which is not defined", name, source)
		}
		servers = servers[i : i+1]
	}
	ns, n, err := splitName(name)
	if err != nil {
		return NamedSource{}, nil, err
	}
	var tried []string
	for _, s := range servers {
		tried = append(tried, s.Name)
		vs, err := s.Source.ListVersions(ctx, ns, n)
		if errors.Is(err, galaxy.ErrNotFound) {
			continue
		}
		if err != nil {
			return NamedSource{}, nil, fmt.Errorf("collection %s: Galaxy server %s: %w", name, s.Name, err)
		}
		return s, vs, nil
	}
	// Wraps galaxy.ErrNotFound, whose text is "not found".
	return NamedSource{}, nil, fmt.Errorf("collection %s %w on %s", name, galaxy.ErrNotFound, strings.Join(tried, ", "))
}

// warm looks up, a few at a time, the names not listed yet: their version
// lists and the detail of the version each would get now. The loop then
// finds them cached. An error is left for the loop to hit and report.
func (r *resolver) warm(ctx context.Context, names []string) {
	var todo []string
	for _, n := range names {
		if _, listed := r.versions[n]; !listed {
			todo = append(todo, n)
		}
	}
	eachAtOnce(len(todo), func(i int) {
		if p, err := r.choose(ctx, todo[i], r.constraints(todo[i])); err == nil {
			_, _ = r.fetch(ctx, todo[i], p)
		}
	})
}

// find locates name on a server and caches its version list.
func (r *resolver) find(ctx context.Context, name string) ([]galaxy.VersionSummary, error) {
	r.mu.Lock()
	vs, ok := r.versions[name]
	r.mu.Unlock()
	if ok {
		return vs, nil
	}
	home, vs, err := FindVersions(ctx, r.servers, name, r.source[name])
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.home[name], r.versions[name] = home, vs
	r.mu.Unlock()
	return vs, nil
}

// RequiresAnsible reports whether a collection's requires_ansible range
// holds core. An empty or unparsable range holds everything.
func RequiresAnsible(requires string, core pep440.Version) bool {
	if strings.TrimSpace(requires) == "" {
		return true
	}
	s, err := pep440.ParseSpecifier(requires)
	return err != nil || s.Contains(core)
}

type candidate struct {
	raw      string
	v        *semver.Version
	requires string
}

func (r *resolver) choose(ctx context.Context, name string, cons []string) (*picked, error) {
	var checks []*semver.Constraints
	var shown []string
	for _, c := range cons {
		nc := spec.NormalizeConstraint(c)
		sc, err := semver.NewConstraint(nc)
		if err != nil {
			return nil, fmt.Errorf("collection %s: invalid version constraint %q: %w", name, c, err)
		}
		checks = append(checks, sc)
		if nc != "*" && !slices.Contains(shown, nc) {
			shown = append(shown, nc)
		}
	}
	if p := r.prefer[name]; p.Detail != nil {
		if v, err := semver.NewVersion(p.Version); err == nil && !slices.ContainsFunc(checks, func(sc *semver.Constraints) bool { return !sc.Check(v) }) {
			return &picked{version: p.Version, server: p.Server, detail: p.Detail}, nil
		}
	}
	vs, err := r.find(ctx, name)
	if err != nil {
		return nil, err
	}
	var all []candidate
	for _, v := range vs {
		sv, err := semver.NewVersion(v.Version)
		if err != nil {
			continue
		}
		all = append(all, candidate{v.Version, sv, v.RequiresAnsible})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].v.GreaterThan(all[j].v) })

	var usable []candidate
	for _, c := range all {
		ok := true
		for _, sc := range checks {
			if !sc.Check(c.v) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if RequiresAnsible(c.requires, r.core) {
			usable = append(usable, c)
		}
	}
	if len(usable) == 0 {
		// Is the core the only thing standing in the way?
		if len(all) > 0 && !slices.ContainsFunc(all, func(c candidate) bool { return RequiresAnsible(c.requires, r.core) }) {
			return nil, fmt.Errorf("%s: every published version needs ansible-core %s", name, all[0].requires)
		}
		want := "*"
		if len(shown) > 0 {
			want = strings.Join(shown, ", ")
		}
		return nil, fmt.Errorf("no version of %s satisfies %s with ansible-core %s", name, want, r.core)
	}
	pick := usable[0].raw
	if want, ok := r.prefer[name]; ok && slices.ContainsFunc(usable, func(c candidate) bool { return c.raw == want.Version }) {
		pick = want.Version
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return &picked{version: pick, server: r.home[name].Name}, nil
}

func (r *resolver) fetch(ctx context.Context, name string, p *picked) (*galaxy.VersionDetail, error) {
	if p.detail != nil {
		return p.detail, nil
	}
	key := name + " " + p.version
	r.mu.Lock()
	d, home := r.details[key], r.home[name]
	r.mu.Unlock()
	if d != nil {
		return d, nil
	}
	ns, n, _ := splitName(name)
	d, err := home.Source.GetVersion(ctx, ns, n, p.version)
	if err != nil {
		return nil, fmt.Errorf("collection %s %s: Galaxy server %s: %w", name, p.version, p.server, err)
	}
	r.mu.Lock()
	r.details[key] = d
	r.mu.Unlock()
	return d, nil
}

// result returns the collections reachable from shale.yml's requests.
func (r *resolver) result() []lock.CollectionLock {
	live := map[string]bool{rootRequirer: true}
	var walk func(by string)
	walk = func(by string) {
		for dep := range r.contrib[by] {
			if !live[dep] {
				live[dep] = true
				walk(dep)
			}
		}
	}
	walk(rootRequirer)
	var out []lock.CollectionLock
	for _, name := range sortedKeys(r.chosen) {
		if !live[name] {
			continue
		}
		p := r.chosen[name]
		c := lock.CollectionLock{
			Name: name, Version: p.version, Server: p.server,
			URL: p.detail.DownloadURL, SHA256: p.detail.SHA256,
		}
		for _, by := range sortedKeys(r.contrib) {
			if _, ok := r.contrib[by][name]; ok && live[by] {
				c.RequiredBy = append(c.RequiredBy, by)
			}
		}
		out = append(out, c)
	}
	return out
}
