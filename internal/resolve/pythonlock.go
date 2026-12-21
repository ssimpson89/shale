package resolve

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/spec"
	"github.com/ssimpson89/shale/internal/uv"
)

// pyTarget is what one platform's Python packages are resolved for.
type pyTarget struct {
	version string // 3.12
	uvPlat  string // aarch64-manylinux_2_39, uv's --python-platform
	tags    pypi.Target
}

func newTarget(pyVer, glibc, plat string) (pyTarget, error) {
	_, minorText, _ := strings.Cut(pyVer, ".")
	minorText, _, _ = strings.Cut(minorText, ".")
	pyMinor, err := strconv.Atoi(minorText)
	if err != nil {
		return pyTarget{}, fmt.Errorf("python version %q is not 3.<minor>", pyVer)
	}
	_, glibcText, _ := strings.Cut(glibc, ".")
	glibcMinor, err := strconv.Atoi(glibcText)
	if err != nil {
		return pyTarget{}, fmt.Errorf("glibc version %q is not 2.<minor>", glibc)
	}
	arch, ok := map[string]string{"linux/amd64": "x86_64", "linux/arm64": "aarch64"}[plat]
	if !ok {
		return pyTarget{}, fmt.Errorf("unsupported platform %s", plat)
	}
	return pyTarget{pyVer, fmt.Sprintf("%s-manylinux_2_%d", arch, glibcMinor), pypi.Target{PythonMinor: pyMinor, Arch: arch, GlibcMinor: glibcMinor}}, nil
}

// python locks one platform: the packages, and for those that only come as
// an sdist, what building them needs.
func (l *locker) python(ctx context.Context, r *spec.Merged, vl, ov *lock.VariantLock, plat string, reqs []lock.Requirement, opts Options) (*lock.PythonLock, error) {
	t, err := newTarget(TargetPython(r.Def, vl.BaseFacts), vl.BaseFacts.Glibc, plat)
	if err != nil {
		return nil, err
	}
	prev := oldPython(ov, plat)
	if prev == nil {
		prev = &lock.PythonLock{}
	}
	// Files picked for another target do not carry over; versions do.
	same := prev.Platform == t.uvPlat && prev.PythonVersion == t.version
	l.note(r.Name, "python %s", plat)
	pins, err := l.compile(ctx, r, t, reqs, slices.Concat(prev.Wheels, prev.Sdists), same, opts)
	if err != nil {
		return nil, err
	}
	pl := &lock.PythonLock{PythonVersion: t.version, Platform: t.uvPlat}
	for _, p := range pins {
		if pypi.IsWheel(p.File) {
			pl.Wheels = append(pl.Wheels, p)
		} else {
			pl.Sdists = append(pl.Sdists, p)
		}
	}
	if len(pl.Sdists) == 0 {
		return pl, nil
	}
	breqs, err := l.buildRequirements(ctx, r.Def.Python.Index, pl.Sdists)
	if err != nil {
		return nil, err
	}
	if pl.Build, err = l.compile(ctx, r, t, breqs, prev.Build, same, opts); err != nil {
		return nil, fmt.Errorf("build requirements of the sdists: %w", err)
	}
	for _, p := range pl.Build {
		if !pypi.IsWheel(p.File) {
			return nil, fmt.Errorf("%s needs %s %s to build, which has no wheel for Python %s on %s: shale builds the packages themselves from source, never their build tools", strings.Join(p.Via, ", "), p.Name, p.Version, t.version, t.tags.Arch)
		}
	}
	return pl, nil
}

// compile runs uv for reqs, says in each pin's via what in shale.yml (or which
// collection or sdist) asked for it, and picks each pin's file. A pin in
// previous with the same version and hashes keeps its file when reuse is set,
// without asking the index.
func (l *locker) compile(ctx context.Context, r *spec.Merged, t pyTarget, reqs []lock.Requirement, previous []lock.PythonPin, reuse bool, opts Options) ([]lock.PythonPin, error) {
	// uv --no-build can still execute editable requirements. In a preview,
	// enforce the same named-package restriction on every input, including
	// project entries, build requirements and previous pins.
	if opts.PreviewOnly {
		for _, q := range reqs {
			if !plainRequirement(q.Line) || strings.ContainsAny(q.Source, "\r\n") {
				return nil, fmt.Errorf("MCP preview only accepts named Python requirements, got %q", q.Line)
			}
		}
		for _, pin := range previous {
			if !plainRequirement(pin.Name + "==" + pin.Version) {
				return nil, fmt.Errorf("MCP preview requires named Python pins in shale.lock")
			}
		}
	}
	index := l.d.PyPI(r.Def.Python.Index)
	pins, err := uv.Compile(ctx, uv.CompileRequest{
		Binary: l.d.UV, PythonVersion: t.version, PythonPlatform: t.uvPlat, Index: index.Index, Token: index.Token,
		CacheDir: filepath.Join(l.d.CacheDir, "uv"), Requirements: reqs, Previous: previous, Upgrade: opts.Update, PreviewOnly: opts.PreviewOnly,
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "interpreter") {
			return nil, fmt.Errorf("shale needs a python3 on PATH so uv can resolve (on macOS, /usr/bin/python3 may be the Xcode install stub): %w", err)
		}
		// uv's hints name its own flags; the user sets shale.yml keys.
		msg := strings.NewReplacer("`--python-version`", "python.version (or python.interpreter) in shale.yml",
			"--python-version", "python.version (or python.interpreter) in shale.yml").Replace(err.Error())
		return nil, fmt.Errorf("Python %s: %s", t.version, msg)
	}

	sources := map[string][]string{} // normalised name -> requirement sources
	for _, q := range reqs {
		if n := lineName(q.Line); n != "" && !slices.Contains(sources[n], q.Source) {
			sources[n] = append(sources[n], q.Source)
		}
	}
	// uv names the input file shale wrote ("-r requirements.in") for a package
	// asked for directly; record what asked for it instead.
	for i := range pins {
		var via []string
		for _, v := range pins[i].Via {
			if v == "-r requirements.in" {
				via = append(via, sources[pypi.NormalizeName(pins[i].Name)]...)
			} else {
				via = append(via, v)
			}
		}
		pins[i].Via = slices.Compact(via)
	}

	old := map[string]lock.PythonPin{}
	if reuse {
		for _, p := range previous {
			old[pypi.NormalizeName(p.Name)+"=="+p.Version] = p
		}
	}
	errs := make([]error, len(pins))
	eachAtOnce(len(pins), func(i int) {
		p := &pins[i]
		if o, ok := old[pypi.NormalizeName(p.Name)+"=="+p.Version]; ok && o.File != "" && subset(o.Hashes, p.Hashes) {
			p.File, p.Hashes = o.File, o.Hashes
			return
		}
		files, err := index.Files(ctx, p.Name)
		if err == nil {
			err = pick(p, files, t.tags)
		}
		if err != nil {
			errs[i] = fmt.Errorf("%s %s: %w", p.Name, p.Version, err)
		}
	})
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return pins, nil
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(h string) bool { return !slices.Contains(b, h) })
}

// pick sets p.File to the file the build installs for t (the best wheel that
// fits, else the sdist) and trims p.Hashes to the files t can install plus the
// sdist. Only files whose hash uv locked count.
func pick(p *lock.PythonPin, files []pypi.File, t pypi.Target) error {
	want, err := pep440.Parse(p.Version)
	if err != nil {
		return err
	}
	var wheels, keep []string
	sdist := ""
	for _, f := range files {
		h := "sha256:" + f.SHA256
		v, err := pep440.Parse(pypi.Version(f.Filename, p.Name))
		if err != nil || v.Compare(want) != 0 || !slices.Contains(p.Hashes, h) {
			continue
		}
		switch {
		case pypi.WheelCompatible(f.Filename, t):
			wheels = append(wheels, f.Filename)
			keep = append(keep, h)
		case pypi.IsSdist(f.Filename) && sdist == "":
			sdist = f.Filename
			keep = append(keep, h)
		}
	}
	p.File = pypi.Best(wheels, t)
	if p.File == "" {
		p.File = sdist
	}
	if p.File == "" {
		return fmt.Errorf("no wheel for Python 3.%d on %s and no sdist", t.PythonMinor, t.Arch)
	}
	slices.Sort(keep)
	p.Hashes = slices.Compact(keep)
	return nil
}

// buildRequirements reads each sdist's [build-system] requires, downloading
// the sdist into the cache.
func (l *locker) buildRequirements(ctx context.Context, index string, sdists []lock.PythonPin) ([]lock.Requirement, error) {
	var out []lock.Requirement
	for _, p := range sdists {
		path, err := l.d.PyPI(index).Fetch(ctx, l.d.CacheDir, p.Name, p.File, p.Hashes)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", p.Name, p.Version, err)
		}
		reqs, err := buildRequires(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.File, err)
		}
		src := "sdist " + p.Name + " " + p.Version
		for _, line := range reqs {
			if !allowedRequirement.MatchString(strings.TrimSpace(line)) {
				return nil, fmt.Errorf("%s declares the build requirement %q, which shale cannot lock: only a package name with an optional version range and marker is accepted", src, line)
			}
			out = append(out, lock.Requirement{Line: line, Source: src})
		}
	}
	return out, nil
}

// defaultBuildRequires is what pip assumes for an sdist that has no
// [build-system] table.
var defaultBuildRequires = []string{"setuptools>=40.8.0"}

// buildRequires returns the [build-system] requires of the sdist at path, a
// .tar.gz or .zip whose pyproject.toml sits in its one top directory.
func buildRequires(path string) ([]string, error) {
	data, err := pyproject(path)
	if err != nil || data == nil {
		return defaultBuildRequires, err
	}
	var d struct {
		BuildSystem *struct {
			Requires *[]string `toml:"requires"`
		} `toml:"build-system"`
	}
	if _, err := toml.Decode(string(data), &d); err != nil {
		return nil, fmt.Errorf("pyproject.toml: %w", err)
	}
	if d.BuildSystem == nil || d.BuildSystem.Requires == nil {
		return defaultBuildRequires, nil
	}
	return *d.BuildSystem.Requires, nil
}

// pyproject returns <top>/pyproject.toml from an sdist, or nil when it has
// none.
func pyproject(path string) ([]byte, error) {
	isIt := func(name string) bool {
		top, rest, ok := strings.Cut(strings.TrimPrefix(name, "./"), "/")
		return ok && top != "" && rest == "pyproject.toml"
	}
	const limit = 1 << 20
	if strings.HasSuffix(path, ".zip") {
		z, err := zip.OpenReader(path)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		for _, f := range z.File {
			if isIt(f.Name) {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, limit))
			}
		}
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && isIt(h.Name) {
			return io.ReadAll(io.LimitReader(tr, limit))
		}
	}
}
