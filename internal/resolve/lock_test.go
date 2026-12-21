package resolve

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	regclient "github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/spec"
)

func pushImage(t *testing.T, host, ref string, files map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for p, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	tw.Close()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	cf, _ := img.ConfigFile()
	cf.OS, cf.Architecture = "linux", "amd64"
	if img, err = mutate.ConfigFile(img, cf); err != nil {
		t.Fatal(err)
	}
	r, err := name.ParseReference(host + "/" + ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
}

// pyFile is one file the fake index serves.
type pyFile struct{ project, name, body string }

func sha(body string) string { s := sha256.Sum256([]byte(body)); return hex.EncodeToString(s[:]) }

// sdistWith is a .tar.gz sdist whose pyproject.toml says requires.
func sdistWith(top, pyproject string) string {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: top + "/pyproject.toml", Mode: 0o644, Size: int64(len(pyproject)), Typeflag: tar.TypeReg})
	io.WriteString(tw, pyproject)
	tw.Close()
	gz.Close()
	return buf.String()
}

// pyFiles is what the fake index has. ansible-core 2.16.14 also has a wheel
// for another platform, which shale.lock must not keep.
var pyFiles = []pyFile{
	{"ansible-core", "ansible_core-2.16.14-py3-none-any.whl", "ac"},
	{"ansible-core", "ansible_core-2.16.14-cp312-cp312-manylinux_2_17_aarch64.whl", "ac-arm"},
	{"ansible-core", "ansible_core-2.16.14.tar.gz", "ac-sdist"},
	{"ansible-core", "ansible_core-2.16.3.tar.gz", "x1"},
	{"ansible-core", "ansible_core-2.17.0.tar.gz", "x2"},
	{"ansible-core", "ansible_core-2.16.14rc1.tar.gz", "x3"},
	{"boto3", "boto3-1.35.0-py3-none-any.whl", "boto3"},
	{"jmespath", "jmespath-1.0.1-py3-none-any.whl", "jmespath"},
	{"sdistonly", "sdistonly-1.0.tar.gz", sdistWith("sdistonly-1.0", "[build-system]\nrequires = [\"setuptools>=61\"]\n")},
	{"setuptools", "setuptools-80.0.0-py3-none-any.whl", "setuptools"},
}

// fakeUV answers like uv pip compile: the build requirements when asked
// for setuptools, else the packages, with every file's hash.
func fakeUV() string {
	h := func(project, version string) string {
		var out []string
		for _, f := range pyFiles {
			if f.project == project && pypi.Version(f.name, project) == version {
				out = append(out, "    --hash=sha256:"+sha(f.body))
			}
		}
		return strings.Join(out, " \\\n")
	}
	return `#!/bin/sh
if grep -q '^setuptools' requirements.in; then
cat > requirements.txt <<'EOT'
setuptools==80.0.0 \
` + h("setuptools", "80.0.0") + `
    # via -r requirements.in
EOT
exit 0
fi
cat > requirements.txt <<'EOT'
ansible-core==2.16.14 \
` + h("ansible-core", "2.16.14") + `
    # via -r requirements.in
boto3==1.35.0 \
` + h("boto3", "1.35.0") + `
    # via -r requirements.in
jmespath==1.0.1 \
` + h("jmespath", "1.0.1") + `
    # via
    #   boto3
    #   -r requirements.in
sdistonly==1.0 \
` + h("sdistonly", "1.0") + `
    # via -r requirements.in
EOT
`
}

type env struct {
	f     *spec.File
	deps  Deps
	gal   *fakeSource
	files *atomic.Int32 // project pages read from the index
}

func newEnv(t *testing.T) *env {
	t.Helper()
	reg := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(reg.Close)
	host := strings.TrimPrefix(reg.URL, "http://")
	pushImage(t, host, "base:9", map[string]string{"etc/os-release": "ID=\"rocky\"\nVERSION_ID=\"9.4\"\n", "usr/bin/dnf": "x"})
	pushImage(t, host, "receptor:v1.6.8", map[string]string{"receptor": "x"})

	files := new(atomic.Int32)
	pyi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, "/files/"); ok {
			for _, f := range pyFiles {
				if f.name == name {
					io.WriteString(w, f.body)
					return
				}
			}
		}
		project, ok := strings.CutPrefix(r.URL.Path, "/simple/")
		project = strings.TrimSuffix(project, "/")
		var list []map[string]any
		for _, f := range pyFiles {
			if f.project == project {
				list = append(list, map[string]any{"filename": f.name, "url": "/files/" + f.name, "hashes": map[string]string{"sha256": sha(f.body)}})
			}
		}
		if !ok || list == nil {
			http.NotFound(w, r)
			return
		}
		files.Add(1)
		w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
		json.NewEncoder(w).Encode(map[string]any{"files": list})
	}))
	t.Cleanup(pyi.Close)

	uvPath := filepath.Join(t.TempDir(), "uv")
	if err := os.WriteFile(uvPath, []byte(fakeUV()), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse([]byte(`schema: shale/v1
image: example.invalid/ee
platforms: [linux/amd64]
base: {image: ` + host + `/base:9}
ansible_core: ">=2.16.14,<2.17"
receptor: {version: "1.6.8", image: ` + host + `/receptor}
python:
  index: ` + pyi.URL + `/simple
  packages: {jmespath: }
system:
  runtime: [rsync]
collections:
  ns.col: "1.0.0"
`))
	if err != nil {
		t.Fatal(err)
	}
	gal := one("ns.col", map[string]fakeVersion{"1.0.0": {
		requires: ">=2.15", python: "boto3>=1.28.0\npyyaml\n",
		bindep: "libxml2-devel [compile platform:rpm]\nopenssl [platform:rpm]\nlibfoo [platform:dpkg]\nunwanted [platform:rpm]\nfoo [default]\n",
	}})
	cache := t.TempDir()
	return &env{f: f, gal: gal, files: files, deps: Deps{
		Galaxy: func(s spec.GalaxyServer) GalaxySource { return onServer{gal, s.URL} },
		// A new client each time, so nothing read is remembered between calls.
		PyPI:     func(u string) *pypi.Client { return &pypi.Client{Index: u} },
		Registry: &regclient.Client{CacheDir: cache, Insecure: true},
		UV:       uvPath, CacheDir: cache,
		Today: func() string { return "2026-12-15" },
	}}
}

func TestLockResolvesVariant(t *testing.T) {
	e := newEnv(t)
	e.f.Shared.System.Exclude = []string{"unwanted"}
	got, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != lock.Schema {
		t.Errorf("schema %q", got.Schema)
	}
	v := got.Variants["default"]
	if v == nil {
		t.Fatal("no default variant")
	}
	if v.AnsibleCore != "2.16.14" {
		t.Errorf("ansible_core %q (the pre-release and 2.17 must be skipped)", v.AnsibleCore)
	}
	if v.BaseFacts.Glibc != "2.34" || v.BaseFacts.PackageManager != "dnf" {
		t.Errorf("facts %+v", v.BaseFacts)
	}
	if v.Images["receptor"].Platforms["linux/amd64"] == "" || len(v.Images) != 1 {
		t.Errorf("images %+v, want receptor alone", v.Images)
	}
	if len(v.Collections) != 1 || v.Collections[0].Version != "1.0.0" || len(v.Collections[0].Python) != 2 {
		t.Errorf("collections %+v", v.Collections)
	}
	var rt, cp []string
	for _, p := range v.System.Runtime {
		rt = append(rt, p.Name)
	}
	for _, p := range v.System.Compile {
		cp = append(cp, p.Name)
	}
	if strings.Join(rt, ",") != "foo,openssl,rsync" {
		t.Errorf("runtime %v", rt)
	}
	if strings.Join(cp, ",") != "libxml2-devel,openssl,python3-devel" {
		t.Errorf("compile %v", cp)
	}
	if strings.Contains(strings.Join(rt, ","), "unwanted") {
		t.Errorf("system.exclude not applied: %v", rt)
	}
	py := v.Python["linux/amd64"]
	if py == nil || py.PythonVersion != "3.9" || py.Platform != "x86_64-manylinux_2_34" {
		t.Fatalf("python %+v", py)
	}
	if len(py.Wheels) != 3 || len(py.Sdists) != 1 || py.Sdists[0].Name != "sdistonly" || py.Sdists[0].File != "sdistonly-1.0.tar.gz" {
		t.Errorf("wheels %+v sdists %+v", py.Wheels, py.Sdists)
	}
	// Only the files this platform can install, plus the sdist.
	core := py.Wheels[0]
	want := []string{"sha256:" + sha("ac"), "sha256:" + sha("ac-sdist")}
	slices.Sort(want)
	if core.Name != "ansible-core" || core.File != "ansible_core-2.16.14-py3-none-any.whl" || !slices.Equal(core.Hashes, want) {
		t.Errorf("ansible-core pin %+v, want the any wheel and hashes %v", core, want)
	}
	// The sdist's build requirement is locked too, as a wheel.
	if len(py.Build) != 1 || py.Build[0].File != "setuptools-80.0.0-py3-none-any.whl" || strings.Join(py.Build[0].Via, ",") != "sdist sdistonly 1.0" {
		t.Errorf("build %+v", py.Build)
	}
	for _, p := range py.Wheels {
		if p.Name == "jmespath" && strings.Join(p.Via, ",") != "boto3,shale.yml" {
			t.Errorf("jmespath via %v", p.Via)
		}
		if p.Name == "boto3" && strings.Join(p.Via, ",") != "collection ns.col 1.0.0" {
			t.Errorf("boto3 via %v", p.Via)
		}
	}
	if v.RefreshDate != "2026-12-15" {
		t.Errorf("refresh date %q", v.RefreshDate)
	}
}

func TestLockReusesUnchangedVariant(t *testing.T) {
	e := newEnv(t)
	var progress strings.Builder
	e.deps.Progress = &progress
	first, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if e.gal.calls.Load() == 0 {
		t.Fatal("first lock should have called Galaxy")
	}
	if !strings.Contains(progress.String(), "resolving versions\n") {
		t.Errorf("progress = %q", progress.String())
	}
	e.gal.calls.Store(0)
	progress.Reset()
	second, err := Lock(context.Background(), e.f, first, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := progress.String(); got != "versions unchanged\n" {
		t.Errorf("progress = %q", got)
	}
	if n := e.gal.calls.Load(); n != 0 {
		t.Errorf("second lock called Galaxy %d times", n)
	}
	if second.Variants["default"] != first.Variants["default"] {
		t.Error("unchanged variant should be copied as is")
	}
	// Naming the collection in Update forces a fresh resolve.
	if _, err := Lock(context.Background(), e.f, first, e.deps, Options{Update: []string{"ns.col"}}); err != nil {
		t.Fatal(err)
	}
	if e.gal.calls.Load() == 0 {
		t.Error("update of a named collection should resolve it again")
	}
}

// A change that leaves the collections' answer standing (a system package
// here) keeps the locked collections without asking Galaxy; a range the
// locked version no longer meets resolves them again.
func TestLockKeepsCollectionsThatStillHold(t *testing.T) {
	e := newEnv(t)
	e.f.Shared.Galaxy = &spec.Galaxy{Servers: []spec.GalaxyServer{{Name: "fake", URL: "https://fake.example/api/"}}}
	first, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	e.f.Shared.System.Runtime = append(e.f.Shared.System.Runtime, spec.SystemPkg{Name: "zip"})
	e.gal.calls.Store(0)
	e.files.Store(0)
	second, err := Lock(context.Background(), e.f, first, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if n := e.gal.calls.Load(); n != 0 {
		t.Errorf("a system package change called Galaxy %d times", n)
	}
	if n := e.files.Load(); n != 0 {
		t.Errorf("unchanged Python pins asked PyPI %d times", n)
	}
	if got := second.Variants["default"]; len(got.Collections) != 1 || got.System.Runtime[len(got.System.Runtime)-1].Name != "zip" {
		t.Errorf("second lock = %+v", got)
	}
	e.f.Shared.Collections["ns.col"] = spec.CollectionReq{Version: ">1.0.0"}
	if _, err := Lock(context.Background(), e.f, second, e.deps, Options{}); err == nil {
		t.Error("a range the locked version misses should resolve again (and find nothing)")
	}
}

// Adding a collection lists only the new one on Galaxy: the locked ones
// come from their cached artifacts.
func TestLockAddedCollectionKeepsTheOthersOffline(t *testing.T) {
	e := newEnv(t)
	e.f.Shared.Galaxy = &spec.Galaxy{Servers: []spec.GalaxyServer{{Name: "fake", URL: "https://fake.example/api/"}}}
	e.gal.cols["ns.dep"] = map[string]fakeVersion{"1.0.0": {}, "1.1.0": {}}
	e.gal.cols["ns.col"]["1.0.0"] = fakeVersion{requires: ">=2.15", deps: map[string]string{"ns.dep": "<1.1"}}
	e.gal.cols["ns.two"] = map[string]fakeVersion{"2.0.0": {deps: map[string]string{"ns.dep": "*"}}}
	first, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	e.f.Shared.Collections["ns.two"] = spec.CollectionReq{}
	e.gal.listed = nil
	second, err := Lock(context.Background(), e.f, first, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.gal.listed, []string{"ns.two"}) {
		t.Errorf("listed %v, want only ns.two", e.gal.listed)
	}
	var got []string
	for _, c := range second.Variants["default"].Collections {
		got = append(got, c.Name+" "+c.Version)
	}
	// ns.dep keeps its locked 1.0.0 although ns.two alone would allow 1.1.0.
	if want := []string{"ns.col 1.0.0", "ns.dep 1.0.0", "ns.two 2.0.0"}; !slices.Equal(got, want) {
		t.Errorf("collections %v, want %v", got, want)
	}
}

func TestLockRejectsInjectedRequirement(t *testing.T) {
	e := newEnv(t)
	e.gal.cols["ns.col"]["1.0.0"] = fakeVersion{python: "--extra-index-url https://evil.example\n"}
	_, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err == nil || !strings.Contains(err.Error(), "ns.col") || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("want an error naming ns.col, got %v", err)
	}
}

func TestLockMissingCollectionNamesServers(t *testing.T) {
	e := newEnv(t)
	e.gal.cols = map[string]map[string]fakeVersion{}
	_, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err == nil || !strings.Contains(err.Error(), "collection ns.col not found on galaxy") {
		t.Fatalf("got %v", err)
	}
}

var _ = galaxy.ErrNotFound
var _ v1.Image

func TestLockUsesTheServerACollectionNames(t *testing.T) {
	e := newEnv(t)
	e.f.Shared.Galaxy = &spec.Galaxy{Servers: []spec.GalaxyServer{{Name: "hub", URL: "https://hub.example.com/api/"}}}
	e.f.Shared.Collections["ns.col"] = spec.CollectionReq{Version: "1.0.0", Source: "hub"}
	e.deps.Galaxy = func(s spec.GalaxyServer) GalaxySource { return onServer{e.gal, s.URL} }
	got, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if c := got.Variants["default"].Collections[0]; c.Server != "hub" {
		t.Errorf("server %q, want hub", c.Server)
	}
}

func TestUpdateMatchesTransitiveNames(t *testing.T) {
	e := newEnv(t)
	first, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// boto3 is declared only by the collection; jmespath only by shale.yml.
	for _, n := range []string{"boto3", "Boto3", "jmespath", "ns.col"} {
		var progress strings.Builder
		e.deps.Progress = &progress
		if _, err := Lock(context.Background(), e.f, first, e.deps, Options{Update: []string{n}}); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if !strings.Contains(progress.String(), "resolving versions") {
			t.Errorf("update %s did not re-resolve the variant: %s", n, progress.String())
		}
	}
	_, err = Lock(context.Background(), e.f, first, e.deps, Options{Update: []string{"no-such-thing"}})
	if err == nil || !strings.Contains(err.Error(), "no-such-thing") {
		t.Fatalf("a typo must be an error, got %v", err)
	}
}

// RefreshBase asks the registry again for the base image only.
func TestLockRefreshBaseTouchesOnlyTheBase(t *testing.T) {
	e := newEnv(t)
	first, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err != nil {
		t.Fatal(err)
	}
	real := first.Variants["default"].Base.Platforms["linux/amd64"]
	old := *first.Variants["default"]
	stale := "sha256:" + strings.Repeat("0", 64)
	old.Base = lock.ImageLock{Ref: old.Base.Ref, Platforms: map[string]string{"linux/amd64": stale}}
	old.Images = map[string]lock.ImageLock{}
	for k, im := range first.Variants["default"].Images {
		old.Images[k] = lock.ImageLock{Ref: im.Ref, Platforms: map[string]string{"linux/amd64": stale}}
	}
	old.RefreshDate = "2026-01-01"
	prev := &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": &old}}
	got, err := Lock(context.Background(), e.f, prev, e.deps, Options{RefreshBase: true})
	if err != nil {
		t.Fatal(err)
	}
	v := got.Variants["default"]
	if v.Base.Platforms["linux/amd64"] != real {
		t.Errorf("base digest not refreshed: %v", v.Base.Platforms)
	}
	if v.Images["receptor"].Platforms["linux/amd64"] != stale || v.RefreshDate != "2026-01-01" {
		t.Errorf("other images or refresh date changed: %+v %s", v.Images, v.RefreshDate)
	}
}

type releases []pypi.Release

func (r releases) Releases(context.Context, string) ([]pypi.Release, error) { return r, nil }

// ansible-core is the newest in range whose Requires-Python admits the
// target Python: >=2.15,<2.17 on Python 3.9 is 2.15.x, not 2.16.x.
func TestAnsibleCoreHonoursRequiresPython(t *testing.T) {
	rs := releases{{Version: "2.15.12", RequiresPython: ">=3.9"}, {Version: "2.15.13", RequiresPython: ">=3.9"}, {Version: "2.16.0", RequiresPython: ">=3.10"}, {Version: "2.16.14", RequiresPython: ">=3.10"}}
	for _, c := range []struct{ python, want string }{{"3.9", "2.15.13"}, {"3.11", "2.16.14"}, {"", "2.16.14"}} {
		got, err := AnsibleCore(context.Background(), rs, ">=2.15,<2.17", "", c.python)
		if err != nil || got != c.want {
			t.Errorf("python %q: got %q, %v; want %s", c.python, got, err, c.want)
		}
	}
	_, err := AnsibleCore(context.Background(), rs, ">=2.16,<2.17", "", "3.9")
	if err == nil || !strings.Contains(err.Error(), "supports Python 3.9 (2.16.14 needs Python >=3.10)") || strings.Contains(err.Error(), "--python") {
		t.Errorf("err = %v", err)
	}
}

// A build requirement that has no wheel is refused with the sdist named:
// shale builds packages from source, never their build tools.
func TestLockRefusesBuildToolsWithoutWheels(t *testing.T) {
	saved := slices.Clone(pyFiles)
	t.Cleanup(func() { pyFiles = saved })
	pyFiles[len(pyFiles)-1] = pyFile{"setuptools", "setuptools-80.0.0.tar.gz", "setuptools"}
	e := newEnv(t)
	_, err := Lock(context.Background(), e.f, nil, e.deps, Options{})
	if err == nil || !strings.Contains(err.Error(), "sdist sdistonly 1.0 needs setuptools 80.0.0 to build, which has no wheel for Python 3.9 on x86_64") {
		t.Fatalf("err = %v", err)
	}
}

func TestPreviewRestrictsEveryCompile(t *testing.T) {
	e := newEnv(t)
	// The fake first pass emits an sdist to exercise the separate compile
	// for build requirements as well.
	script := strings.Replace(fakeUV(), "#!/bin/sh\n", `#!/bin/sh
case " $* " in *" --no-build "*) ;; *) echo "missing --no-build" >&2;exit 1;; esac
case " $* " in *" --refresh "*) ;; *) echo "missing --refresh" >&2;exit 1;; esac
`, 1)
	if err := os.WriteFile(e.deps.UV, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Lock(t.Context(), e.f, nil, e.deps, Options{PreviewOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Variants["default"].Python["linux/amd64"].Build) == 0 {
		t.Fatal("expected build requirements")
	}
}

func TestPreviewRejectsEditableInputs(t *testing.T) {
	for _, req := range []lock.Requirement{
		{Line: "-e .", Source: "shale.yml"},
		{Line: "example\n-e .", Source: "shale.yml"},
		{Line: "example", Source: "sdist example\n-e ."},
	} {
		_, err := new(locker).compile(t.Context(), nil, pyTarget{}, []lock.Requirement{req}, nil, false, Options{PreviewOnly: true})
		if err == nil || !strings.Contains(err.Error(), "named Python requirements") {
			t.Fatalf("accepted %+v: %v", req, err)
		}
	}
}
