package app

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
	"github.com/ssimpson89/shale/internal/uv"
)

// LockResult is what UpdateLock did: whether shale.lock changed, and one line
// for each image, collection, Python package and system package that was
// added, removed or moved to another version.
type LockResult struct {
	Summary []string
	Changed bool
	Created bool // there was no shale.lock before
}

// pins lists what a variant's lock holds, as "kind name" to version. An
// image's version is the start of its digest, one entry per platform.
func pins(v *lock.VariantLock) map[string]string {
	out := map[string]string{}
	images := maps.Clone(v.Images)
	if images == nil {
		images = map[string]lock.ImageLock{}
	}
	images["base"] = v.Base
	for name, img := range images {
		for plat, d := range img.Platforms {
			d = strings.TrimPrefix(d, "sha256:")
			out["image "+name+" "+plat] = d[:min(12, len(d))]
		}
	}
	for _, c := range v.Collections {
		out["collection "+c.Name] = c.Version
	}
	for _, pl := range v.Python {
		for _, p := range slices.Concat(pl.Wheels, pl.Sdists) {
			out["python "+pypi.NormalizeName(p.Name)] = p.Version
		}
		for _, p := range pl.Build {
			out["python build "+pypi.NormalizeName(p.Name)] = p.Version
		}
	}
	for _, ps := range slices.Concat(v.System.Runtime, v.System.Compile) {
		out["system "+ps.Name] = ""
	}
	return out
}

// summarize says what changed from old (nil for none) to next, one line each:
// "+ added", "- removed" or "~ name old -> new". With several variants each
// line starts with the variant's name.
func summarize(old, next *lock.Lock) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(next.Variants)) {
		was := map[string]string{}
		if old != nil && old.Variants[name] != nil {
			was = pins(old.Variants[name])
		}
		now := pins(next.Variants[name])
		prefix := ""
		if len(next.Variants) > 1 {
			prefix = name + ": "
		}
		for _, k := range slices.Sorted(maps.Keys(now)) {
			switch v, had := was[k]; {
			case !had:
				out = append(out, strings.TrimSpace(prefix+"+ "+k+" "+now[k]))
			case v != now[k]:
				out = append(out, prefix+"~ "+k+" "+v+" -> "+now[k])
			}
		}
		for _, k := range slices.Sorted(maps.Keys(was)) {
			if _, ok := now[k]; !ok {
				out = append(out, strings.TrimSpace(prefix+"- "+k+" "+was[k]))
			}
		}
	}
	return out
}

// UpdateLock resolves every variant and writes shale.lock. The file is written
// only after every variant has resolved. With dryRun it only reports.
func UpdateLock(ctx context.Context, ws *Workspace, s Settings, o resolve.Options, dryRun bool) (*LockResult, error) {
	next, text, res, err := resolveLock(ctx, ws, s, ws.File, o)
	if err != nil || !res.Changed || dryRun {
		return res, err
	}
	if err := ws.write(nil, text); err != nil {
		return nil, err
	}
	ws.Lock = next
	return res, nil
}

// resolveLock resolves f against the workspace's shale.lock and says what would
// change. It writes nothing.
func resolveLock(ctx context.Context, ws *Workspace, s Settings, f *spec.File, o resolve.Options) (*lock.Lock, []byte, *LockResult, error) {
	resolver := s.Resolve
	if resolver == nil {
		var err error
		if resolver, err = realResolver(ctx, s); err != nil {
			return nil, nil, nil, err
		}
	}
	next, err := resolver(ctx, f, ws.Lock, o)
	if err != nil {
		return nil, nil, nil, err
	}
	newText, err := lock.Encode(next)
	if err != nil {
		return nil, nil, nil, err
	}
	res := &LockResult{Changed: string(ws.LockText) != string(newText), Created: ws.LockText == nil}
	if res.Changed {
		res.Summary = summarize(ws.Lock, next)
	}
	return next, newText, res, nil
}

// realResolver is resolve.Lock with the real Galaxy, PyPI, registry and uv.
func realResolver(ctx context.Context, s Settings) (func(context.Context, *spec.File, *lock.Lock, resolve.Options) (*lock.Lock, error), error) {
	uvPath, err := uv.Ensure(ctx, s.CacheDir, s.UVOverride)
	if err != nil {
		return nil, err
	}
	d := resolve.Deps{
		Galaxy:   s.galaxy,
		PyPI:     s.index,
		Registry: &registry.Client{CacheDir: s.CacheDir, Mirrors: s.Mirrors},
		UV:       uvPath,
		CacheDir: s.CacheDir,
		Today:    func() string { return time.Now().UTC().Format("2006-01-02") },
		Progress: s.Progress,
	}
	return func(ctx context.Context, f *spec.File, old *lock.Lock, o resolve.Options) (*lock.Lock, error) {
		return resolve.Lock(ctx, f, old, d, o)
	}, nil
}
