package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// editYML follows the shape of a typical project: collections live in the
// variants, python packages are shared.
const editYML = `schema: shale/v1
image: ghcr.io/example/ee

# Shared by both variants.
base:
  update: true

system:
  runtime:
    - git-core
    - rsync

python:
  packages:
    boto3:
    proxmoxer: ">=2.3"

variants:
  default:
    base:
      image: rockylinux/rockylinux:10
    ansible_core: ">=2.20.0,<2.21"
    collections:
      ansible.posix: "2.2.2"
      community.general: "13.4.0"

  legacy:
    # This list does not follow the default variant.
    base:
      image: rockylinux/rockylinux:9-minimal
    ansible_core: ">=2.16.14,<2.17"
    collections:
      ansible.posix: "2.2.2"
      community.general: "11.4.9"
`

type fakeGalaxy map[string][]galaxy.VersionSummary

func (f fakeGalaxy) ListVersions(_ context.Context, ns, name string) ([]galaxy.VersionSummary, error) {
	vs, ok := f[ns+"."+name]
	if !ok {
		return nil, galaxy.ErrNotFound
	}
	return vs, nil
}
func (f fakeGalaxy) GetVersion(context.Context, string, string, string) (*galaxy.VersionDetail, error) {
	return nil, galaxy.ErrNotFound
}
func (fakeGalaxy) Download(context.Context, string, string, string) error {
	return errors.New("no downloads in tests")
}

type fakePyPI struct{}

func (fakePyPI) Releases(context.Context, string) ([]pypi.Release, error) {
	var out []pypi.Release
	for _, v := range []string{"2.16.13", "2.16.14", "2.17.0", "2.20.0", "2.20.1"} {
		out = append(out, pypi.Release{Version: v})
	}
	return out, nil
}

// testSettings answers Galaxy from g and resolves every lock to an empty one.
func testSettings(g fakeGalaxy) Settings {
	return Settings{
		Galaxy: func(spec.GalaxyServer) resolve.GalaxySource { return g },
		PyPI:   fakePyPI{},
		Resolve: func(context.Context, *spec.File, *lock.Lock, resolve.Options) (*lock.Lock, error) {
			return &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}}, nil
		},
	}
}

func disk(t *testing.T, ws *Workspace) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws.Dir, "shale.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAddCollectionNoVariantGoesShared(t *testing.T) {
	ws := open(t, editYML)
	g := fakeGalaxy{"community.vyos": {
		{Version: "5.0.0", RequiresAnsible: ">=2.16.0"},
		{Version: "6.1.0", RequiresAnsible: ">=2.17.0"},
		{Version: "7.0.0-rc1", RequiresAnsible: ">=2.17.0"},
	}}
	ch, err := add1(context.Background(), ws, testSettings(g), "collection", "community.vyos", "", "")
	if err != nil {
		t.Fatal(err)
	}
	// From legacy's newest (5.0.0) to the major above default's (6.1.0).
	if got := ws.File.Shared.Collections["community.vyos"].Version; got != ">=5.0.0,<7" {
		t.Errorf("shared range %q", got)
	}
	for _, v := range []string{"default", "legacy"} {
		if _, ok := ws.File.Variants[v].Collections["community.vyos"]; ok {
			t.Errorf("collection landed in variant %s", v)
		}
	}
	if on := disk(t, ws); !strings.Contains(on, "# This list does not follow the default variant.\n") || !strings.Contains(ch.Diff, "+  community.vyos: \">=5.0.0,<7\"") {
		t.Errorf("disk or diff wrong:\n%s\n%s", on, ch.Diff)
	}
}

func TestAddCollectionUsesLockedCore(t *testing.T) {
	ws := open(t, editYML)
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"legacy": {AnsibleCore: "2.16.14"}}}
	g := fakeGalaxy{"community.vyos": {
		{Version: "5.0.0", RequiresAnsible: ">=2.16.0"},
		{Version: "6.1.0", RequiresAnsible: ">=2.17.0"},
	}}
	_, err := add1(context.Background(), ws, testSettings(g), "collection", "community.vyos", "", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if got := ws.File.Variants["legacy"].Collections["community.vyos"].Version; got != ">=5.0.0,<6" {
		t.Errorf("legacy range %q", got)
	}
}

func TestAddCollectionIncompatibleNamedVariant(t *testing.T) {
	ws := open(t, editYML)
	before := disk(t, ws)
	g := fakeGalaxy{"community.proxmox": {
		{Version: "1.0.0", RequiresAnsible: ">=2.17.0"},
		{Version: "2.0.0", RequiresAnsible: ">=2.17.0"},
	}}
	_, err := add1(context.Background(), ws, testSettings(g), "collection", "community.proxmox", "", "legacy")
	want := "community.proxmox does not work with variant legacy (ansible_core >=2.16.14,<2.17): every release needs ansible-core >=2.17.0; nothing written"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	if disk(t, ws) != before {
		t.Error("file changed")
	}
}

func TestAddCollectionNotFoundNamesServers(t *testing.T) {
	ws := open(t, editYML)
	_, err := add1(context.Background(), ws, testSettings(fakeGalaxy{}), "collection", "no.such", "", "default")
	if err == nil || !strings.Contains(err.Error(), "no.such not found on galaxy") {
		t.Fatalf("got %v", err)
	}
}

func TestChangeCollectionKeepsSource(t *testing.T) {
	const y = `schema: shale/v1
base: {image: rockylinux/rockylinux:10}
ansible_core: ">=2.20,<2.21"
galaxy:
  servers:
    - {name: public, url: https://galaxy.example/}
    - {name: hub, url: https://hub.example/}
collections:
  mycorp.internal:
    version: "1.0.0"
    source: hub
variants:
  default: {}
  other: {}
`
	s := testSettings(nil)
	s.Galaxy = func(server spec.GalaxyServer) resolve.GalaxySource {
		if server.Name == "hub" {
			return fakeGalaxy{"mycorp.internal": {{Version: "2.0.0"}}}
		}
		return fakeGalaxy{"mycorp.internal": {{Version: "1.0.0"}}}
	}
	for _, variant := range []string{"", "default"} {
		ws := open(t, y)
		if _, err := add1(t.Context(), ws, s, "collection", "mycorp.internal", ">=2", variant); err != nil {
			t.Fatal(err)
		}
		r, err := ws.File.Merged("default")
		if err != nil {
			t.Fatal(err)
		}
		if c := r.Def.Collections["mycorp.internal"]; c.Version != ">=2" || c.Source != "hub" {
			t.Fatalf("%+v", c)
		}
	}
}

func TestAddPythonShared(t *testing.T) {
	ws := open(t, editYML)
	if _, err := add1(context.Background(), ws, testSettings(nil), "python", "httpx", "", ""); err != nil {
		t.Fatal(err)
	}
	v, ok := ws.File.Shared.Python.Packages["httpx"]
	if !ok || v != "" {
		t.Errorf("shared packages %v", ws.File.Shared.Python.Packages)
	}
	if !strings.Contains(disk(t, ws), "    boto3:\n    httpx:\n    proxmoxer:") && !strings.Contains(disk(t, ws), "    proxmoxer: \">=2.3\"\n    httpx:\n") {
		t.Errorf("placement:\n%s", disk(t, ws))
	}
	// Adding it again without a range is an error, not a silent reset.
	if _, err := add1(context.Background(), ws, testSettings(nil), "python", "proxmoxer", "", ""); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("duplicate add: %v", err)
	}
}

func TestAddPythonRangeAndSystem(t *testing.T) {
	ws := open(t, editYML)
	if _, err := add1(context.Background(), ws, testSettings(nil), "python", "pexpect", ">=4.5", "legacy"); err != nil {
		t.Fatal(err)
	}
	if got := ws.File.Variants["legacy"].Python.Packages["pexpect"]; got != ">=4.5" {
		t.Errorf("got %q", got)
	}
	if _, err := add1(context.Background(), ws, testSettings(nil), "system", "sshpass", "", ""); err != nil {
		t.Fatal(err)
	}
	rt := ws.File.Shared.System.Runtime
	if len(rt) != 3 || rt[2].Name != "sshpass" {
		t.Errorf("runtime %v", rt)
	}
}

func TestExcludeAndRestoreSharedEntry(t *testing.T) {
	ws := open(t, editYML)
	if _, err := remove1(ws, "python", "proxmoxer", "legacy"); err != nil {
		t.Fatal(err)
	}
	r, _ := ws.File.Merged("legacy")
	if _, ok := r.Def.Python.Packages["proxmoxer"]; ok {
		t.Fatal("still inherited")
	}
	if _, err := remove1(ws, "python", "proxmoxer", "legacy"); err == nil {
		t.Fatal("duplicate exclusion accepted")
	}
	if _, err := add1(t.Context(), ws, testSettings(nil), "python", "proxmoxer", "", "legacy"); err != nil {
		t.Fatal(err)
	}
	r, _ = ws.File.Merged("legacy")
	if r.Def.Python.Packages["proxmoxer"] != ">=2.3" || strings.Contains(disk(t, ws), "exclude:") {
		t.Fatal(disk(t, ws))
	}
	if _, err := remove1(ws, "python", "proxmoxer", "legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := remove1(ws, "python", "proxmoxer", ""); err != nil || strings.Contains(disk(t, ws), "exclude:") {
		t.Fatalf("global removal: %v %s", err, disk(t, ws))
	}
	if _, err := remove1(ws, "python", "nothing", "legacy"); err == nil || !strings.Contains(err.Error(), "not defined for variant legacy") {
		t.Errorf("unknown entry: %v", err)
	}
}

func TestRemoveEverywhere(t *testing.T) {
	ws := open(t, editYML)
	if _, err := remove1(ws, "collection", "community.general", ""); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"default", "legacy"} {
		if _, ok := ws.File.Variants[v].Collections["community.general"]; ok {
			t.Errorf("still in %s", v)
		}
	}
	if _, err := remove1(ws, "collection", "community.general", ""); err == nil || !strings.Contains(err.Error(), "not in shale.yml") {
		t.Errorf("second remove: %v", err)
	}
}

func TestRemoveEverywhereIncludesShared(t *testing.T) {
	ws := open(t, twoVariants)
	// community.general is shared and legacy overrides it.
	if _, err := remove1(ws, "collection", "community.general", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := ws.File.Shared.Collections["community.general"]; ok {
		t.Error("shared entry remains")
	}
	if _, ok := ws.File.Variants["legacy"].Collections["community.general"]; ok {
		t.Error("legacy entry remains")
	}
}

func TestRemoveVariantOverrideKeepsShared(t *testing.T) {
	ws := open(t, twoVariants)
	if _, err := remove1(ws, "collection", "community.general", "legacy"); err != nil {
		t.Fatal(err)
	}
	r, _ := ws.File.Merged("legacy")
	if got := r.Def.Collections["community.general"].Version; got != "13.4.0" {
		t.Errorf("legacy now inherits %q, want the shared 13.4.0", got)
	}
}

func TestRemoveSystem(t *testing.T) {
	ws := open(t, editYML)
	if _, err := remove1(ws, "system", "rsync", ""); err != nil {
		t.Fatal(err)
	}
	if rt := ws.File.Shared.System.Runtime; len(rt) != 1 || rt[0].Name != "git-core" {
		t.Errorf("runtime %v", rt)
	}
}

func TestInitThenAddEachKind(t *testing.T) {
	ws := open(t, Starter("linux/amd64"))
	g := fakeGalaxy{"community.general": {{Version: "11.4.9", RequiresAnsible: ">=2.16.0"}}}
	ctx := context.Background()
	if _, err := add1(ctx, ws, testSettings(g), "collection", "community.general", "", ""); err != nil {
		t.Fatalf("add collection: %v", err)
	}
	if _, err := add1(ctx, ws, testSettings(g), "python", "requests", "", ""); err != nil {
		t.Fatalf("add python: %v", err)
	}
	if _, err := add1(ctx, ws, testSettings(g), "system", "git-core", "", ""); err != nil {
		t.Fatalf("add system: %v", err)
	}
	on := disk(t, ws)
	if _, err := spec.Parse([]byte(on)); err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, on)
	}
	ci, pi := strings.Index(on, "collections:"), strings.Index(on, "python:")
	ai := strings.Index(on, "# amazon.aws")
	if !(ci >= 0 && ci < ai && ai < pi) {
		t.Errorf("example comments must stay under collections, before python:\n%s", on)
	}
	if !strings.Contains(on, "community.general:") || !strings.Contains(on, "requests:") || !strings.Contains(on, "- git-core") {
		t.Errorf("entries missing:\n%s", on)
	}
}

func TestAddIntoEmptyFlowAtAnyPath(t *testing.T) {
	ws := open(t, "schema: shale/v1\nimage: x\nbase:\n  image: rockylinux/rockylinux:9\nansible_core: \">=2.16,<2.17\"\npython:\n  packages: {}\nsystem:\n  runtime: []\n")
	ctx := context.Background()
	if _, err := add1(ctx, ws, testSettings(nil), "python", "requests", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := add1(ctx, ws, testSettings(nil), "system", "git-core", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := ws.File.Shared.Python.Packages["requests"]; !ok {
		t.Errorf("requests missing:\n%s", disk(t, ws))
	}
}

func add1(ctx context.Context, ws *Workspace, s Settings, kind, name, rng, variant string) (*Change, error) {
	return Add(ctx, ws, s, []Entry{{kind, name, rng}}, variant)
}

func remove1(ws *Workspace, kind, name, variant string) (*Change, error) {
	return Remove(context.Background(), ws, testSettings(nil), []Entry{{kind, name, ""}}, variant)
}

func TestAddSeveralWritesOnce(t *testing.T) {
	ws := open(t, editYML)
	ch, err := Add(context.Background(), ws, testSettings(nil), []Entry{{"python", "httpx", ""}, {"system", "sshpass", ""}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ch.Diff, "httpx") || !strings.Contains(ch.Diff, "sshpass") {
		t.Errorf("diff = %s", ch.Diff)
	}
	if _, ok := ws.File.Shared.Python.Packages["httpx"]; !ok {
		t.Errorf("httpx missing:\n%s", disk(t, ws))
	}
}

func TestAddInvalidResultWritesNothing(t *testing.T) {
	ws := open(t, editYML)
	before := disk(t, ws)
	_, err := Add(context.Background(), ws, testSettings(nil), []Entry{{"python", "bad name", ""}}, "")
	if err == nil {
		t.Fatal("bad name accepted")
	}
	if disk(t, ws) != before {
		t.Error("file changed")
	}
}

func TestInferKind(t *testing.T) {
	cases := []struct {
		name           string
		python, system bool
		want, wantErr  string
	}{
		{"community.general", false, false, "collection", ""},
		{"boto3", true, false, "python", ""},
		{"zope.interface", true, false, "python", ""},
		{"git-core", false, true, "system", ""},
		{"boto3", false, false, "", "say what it is with --python or --system"},
		{"zope.interface.x", false, false, "", "not a collection name"},
		{"x", true, true, "", "cannot be used together"},
	}
	for _, c := range cases {
		got, err := InferKind(c.name, c.python, c.system)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err %v, want %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v, want %q", c.name, got, err, c.want)
		}
	}
}

func TestEditWritesNothingWhenResolvingFails(t *testing.T) {
	ws := open(t, editYML)
	before := disk(t, ws)
	s := testSettings(nil)
	s.Resolve = func(context.Context, *spec.File, *lock.Lock, resolve.Options) (*lock.Lock, error) {
		return nil, errors.New("no such version")
	}
	_, err := Add(context.Background(), ws, s, []Entry{{"python", "httpx", ""}}, "")
	if err == nil || !strings.Contains(err.Error(), "nothing written: no such version") {
		t.Fatalf("err = %v", err)
	}
	if disk(t, ws) != before {
		t.Error("shale.yml changed")
	}
	if _, err := os.Stat(filepath.Join(ws.Dir, "shale.lock")); err == nil {
		t.Error("shale.lock written")
	}
}

func TestPrepareWritesNothingUntilWrite(t *testing.T) {
	ws := open(t, editYML)
	before := disk(t, ws)
	edits := []Edit{
		{Op: "add", Entry: Entry{Kind: "python", Name: "httpx"}},
		{Op: "remove", Entry: Entry{Name: "rsync"}},
	}
	p, err := Prepare(context.Background(), ws, testSettings(nil), edits)
	if err != nil {
		t.Fatal(err)
	}
	if disk(t, ws) != before {
		t.Fatal("Prepare wrote shale.yml")
	}
	if !strings.Contains(p.Diff, "+    httpx:") || !strings.Contains(p.Diff, "-    - rsync") {
		t.Errorf("diff:\n%s", p.Diff)
	}
	if err := p.Write(); err != nil {
		t.Fatal(err)
	}
	if on := disk(t, ws); !strings.Contains(on, "httpx:") || strings.Contains(on, "- rsync") {
		t.Errorf("written:\n%s", on)
	}
	if _, ok := ws.File.Shared.Python.Packages["httpx"]; !ok {
		t.Error("workspace not updated after Write")
	}
}

func TestPrepareStopsAtFirstBadEdit(t *testing.T) {
	ws := open(t, editYML)
	_, err := Prepare(context.Background(), ws, testSettings(nil), []Edit{{Op: "remove", Entry: Entry{Name: "nothere"}}})
	if err == nil || !strings.Contains(err.Error(), "not in shale.yml") {
		t.Fatalf("got %v", err)
	}
}

func TestPrepareRemoveFindsEarlierAdd(t *testing.T) {
	ws := open(t, editYML)
	edits := []Edit{
		{Op: "add", Entry: Entry{Kind: "python", Name: "httpx"}},
		{Op: "remove", Entry: Entry{Name: "httpx"}},
	}
	p, err := Prepare(context.Background(), ws, testSettings(nil), edits)
	if err != nil {
		t.Fatal(err)
	}
	if p.Diff != "" {
		t.Errorf("diff:\n%s", p.Diff)
	}
}

func TestRemovePythonEverySpelling(t *testing.T) {
	y := strings.Replace(editYML, "      community.general: \"13.4.0\"\n", "      community.general: \"13.4.0\"\n    python:\n      packages:\n        PyYAML:\n", 1)
	y = strings.Replace(y, "      community.general: \"11.4.9\"\n", "      community.general: \"11.4.9\"\n    python:\n      packages:\n        pyyaml: \">=6\"\n", 1)
	ws := open(t, y)
	if _, err := remove1(ws, "python", "PyYAML", ""); err != nil {
		t.Fatal(err)
	}
	if on := disk(t, ws); strings.Contains(strings.ToLower(on), "pyyaml") {
		t.Errorf("a spelling remains:\n%s", on)
	}
	ws = open(t, y)
	if _, err := remove1(ws, "python", "pyyaml", "default"); err != nil {
		t.Fatalf("other spelling: %v", err)
	}
}

func TestChangeSharedRangeSkipsExcludedLegacy(t *testing.T) {
	y := strings.Replace(editYML, "variants:", "collections:\n  community.proxmox: \"1.0.0\"\nvariants:", 1)
	y = strings.Replace(y, "  legacy:", "  legacy:\n    exclude: {collections: [community.proxmox]}", 1)
	ws := open(t, y)
	g := fakeGalaxy{"community.proxmox": {{Version: "2.0.0", RequiresAnsible: ">=2.17.0"}}}
	if _, err := add1(t.Context(), ws, testSettings(g), "collection", "community.proxmox", "2.0.0", ""); err != nil {
		t.Fatal(err)
	}
	r, _ := ws.File.Merged("legacy")
	if _, ok := r.Def.Collections["community.proxmox"]; ok {
		t.Fatal(disk(t, ws))
	}
}
