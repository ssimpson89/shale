package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

func project(t *testing.T, y string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exec(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

const readYML = `schema: shale/v1
base: {image: rockylinux/rockylinux:9}
ansible_core: ">=2.18"
collections:
  ansible.posix: "2.2.2"
variants:
  default:
    collections:
      community.proxmox: "2.0.0"
  legacy: {}
`

// fakes records whether anything that needs the network, the lock or an
// engine was used, and answers for it when it is.
type fakes struct {
	touched []string
	opts    []resolve.Options
}

type fakeGalaxy struct{ f *fakes }

func (g fakeGalaxy) ListVersions(_ context.Context, ns, name string) ([]galaxy.VersionSummary, error) {
	g.f.touched = append(g.f.touched, "galaxy")
	if ns+"."+name == "community.general" {
		return []galaxy.VersionSummary{{Version: "13.4.0"}, {Version: "12.0.0"}}, nil
	}
	return nil, galaxy.ErrNotFound
}
func (g fakeGalaxy) GetVersion(context.Context, string, string, string) (*galaxy.VersionDetail, error) {
	return nil, galaxy.ErrNotFound
}
func (fakeGalaxy) Download(context.Context, string, string, string) error {
	return errors.New("no downloads in tests")
}

type fakePyPI struct{ f *fakes }

func (p fakePyPI) Releases(context.Context, string) ([]pypi.Release, error) {
	p.f.touched = append(p.f.touched, "pypi")
	return []pypi.Release{{Version: "2.20.1"}}, nil
}

type fakeEngine struct{ f *fakes }

func (e fakeEngine) Build(context.Context, engine.BuildRequest, io.Writer) (string, error) {
	e.f.touched = append(e.f.touched, "engine")
	return "", errors.New("fake engine")
}
func (e fakeEngine) Run(context.Context, engine.RunRequest) (*engine.RunResult, error) {
	e.f.touched = append(e.f.touched, "engine")
	return nil, errors.New("fake engine")
}

func (e fakeEngine) Has(context.Context, string) (bool, error) {
	e.f.touched = append(e.f.touched, "engine")
	return false, nil
}
func (e fakeEngine) Save(context.Context, string, string) error {
	e.f.touched = append(e.f.touched, "engine")
	return errors.New("fake engine")
}

// useFakes replaces the network (Galaxy, PyPI, the resolver) and the engine
// for the test. The resolver "locks" every variant of the file as fresh.
func useFakes(t *testing.T) *fakes {
	t.Helper()
	f := &fakes{}
	settingsHook = func(s *app.Settings) {
		s.Galaxy = func(spec.GalaxyServer) resolve.GalaxySource { return fakeGalaxy{f} }
		s.PyPI = fakePyPI{f}
		s.Driver = fakeEngine{f}
		s.Resolve = func(_ context.Context, file *spec.File, _ *lock.Lock, o resolve.Options) (*lock.Lock, error) {
			f.opts = append(f.opts, o)
			f.touched = append(f.touched, "resolve")
			return freshLock(file), nil
		}
	}
	t.Cleanup(func() { settingsHook = nil })
	return f
}

// freshLock is a lock that matches file for each variant's platforms.
func freshLock(file *spec.File) *lock.Lock {
	d := "sha256:" + strings.Repeat("a", 64)
	l := &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}}
	for _, name := range file.VariantNames() {
		r, _ := file.Merged(name)
		img := func(ref string) lock.ImageLock {
			im := lock.ImageLock{Ref: ref, Platforms: map[string]string{}}
			for _, p := range r.Platforms {
				im.Platforms[p] = d
			}
			return im
		}
		vl := &lock.VariantLock{
			InputsHash:  lock.InputsHash(r),
			Base:        img(r.Def.Base.Image),
			BaseFacts:   lock.BaseFacts{PackageManager: "dnf"},
			AnsibleCore: "2.20.1",
			RefreshDate: "2026-01-02",
			Python:      map[string]*lock.PythonLock{},
		}
		for _, p := range r.Platforms {
			vl.Python[p] = &lock.PythonLock{PythonVersion: "3.12", Wheels: []lock.PythonPin{
				testPin("ansible-core", "2.20.1", "ansible_core-2.20.1-py3-none-any.whl"), testPin("pip", "26.0.1", "pip-26.0.1-py3-none-any.whl"),
			}}
		}
		l.Variants[name] = vl
	}
	return l
}

// testFiles are the Python files freshLock pins, by file name.
var testFiles = map[string]string{"ansible_core-2.20.1-py3-none-any.whl": "core", "pip-26.0.1-py3-none-any.whl": "pip"}

func testSum(body string) string { s := sha256.Sum256([]byte(body)); return hex.EncodeToString(s[:]) }

func testPin(name, version, file string) lock.PythonPin {
	return lock.PythonPin{Name: name, Version: version, File: file, Hashes: []string{"sha256:" + testSum(testFiles[file])}}
}

// seedPythonCache puts testFiles in shale's cache directory (under $HOME), so
// a build needs no index.
func seedPythonCache(t *testing.T) {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range testFiles {
		p := pypi.CachePath(filepath.Join(cache, "shale"), testSum(body), name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// lockedProjectYML writes yml and a shale.lock that is fresh for the native
// platform and covers every variant.
func lockedProjectYML(t *testing.T, yml string) string {
	t.Helper()
	dir := project(t, yml)
	ws, err := app.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeLock(t, filepath.Join(dir, "shale.lock"), freshLock(ws.File))
	return dir
}

func lockedProject(t *testing.T) string {
	t.Helper()
	return lockedProjectYML(t, "schema: shale/v1\nplatforms: ["+app.NativePlatform()+"]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\n")
}

func twoVariantYML() string {
	return "schema: shale/v1\nplatforms: [" + app.NativePlatform() + "]\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\nvariants:\n  default: {}\n  legacy: {}\n"
}

func mustOpen(t *testing.T, dir string) *app.Workspace {
	t.Helper()
	ws, err := app.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// writeLock writes l to path for a test.
func writeLock(t *testing.T, path string, l *lock.Lock) {
	t.Helper()
	data, err := lock.Encode(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
