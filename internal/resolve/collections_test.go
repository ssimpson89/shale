package resolve

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/pep440"
)

// fakeVersion describes one published collection version.
type fakeVersion struct {
	requires string
	deps     map[string]string
	python   string // requirements.txt content of the artifact
	bindep   string // bindep.txt content of the artifact
}

// fakeSource is an in-memory Galaxy server: collection name -> version -> data.
type fakeSource struct {
	cols   map[string]map[string]fakeVersion
	calls  atomic.Int32
	mu     sync.Mutex
	listed []string // names ListVersions was asked for
}

func (f *fakeSource) ListVersions(_ context.Context, ns, name string) ([]galaxy.VersionSummary, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.listed = append(f.listed, ns+"."+name)
	f.mu.Unlock()
	vs, ok := f.cols[ns+"."+name]
	if !ok {
		return nil, galaxy.ErrNotFound
	}
	var out []galaxy.VersionSummary
	for v, d := range vs {
		out = append(out, galaxy.VersionSummary{Version: v, RequiresAnsible: d.requires})
	}
	return out, nil
}

func (f *fakeSource) GetVersion(ctx context.Context, ns, name, version string) (*galaxy.VersionDetail, error) {
	return f.getVersion(ctx, "https://fake.example/", ns, name, version)
}

// onServer is a fakeSource whose download URLs are on server's host, as a
// real server's are.
type onServer struct {
	*fakeSource
	server string
}

func (o onServer) GetVersion(ctx context.Context, ns, name, version string) (*galaxy.VersionDetail, error) {
	u, _ := url.Parse(o.server)
	return o.getVersion(ctx, u.Scheme+"://"+u.Host+"/", ns, name, version)
}

func (f *fakeSource) getVersion(_ context.Context, base, ns, name, version string) (*galaxy.VersionDetail, error) {
	f.calls.Add(1)
	d, ok := f.cols[ns+"."+name][version]
	if !ok {
		return nil, galaxy.ErrNotFound
	}
	return &galaxy.VersionDetail{
		Namespace: ns, Name: name, Version: version, RequiresAnsible: d.requires,
		DownloadURL: base + ns + "-" + name + "-" + version + ".tar.gz",
		SHA256:      "sha-" + ns + name + version, Dependencies: d.deps,
	}, nil
}

// Download writes a collection artifact holding the fake's requirement files.
// The URL is the one GetVersion made: https://<host>/ns-name-version.tar.gz.
func (f *fakeSource) Download(_ context.Context, u, _, dest string) error {
	f.calls.Add(1)
	parts := strings.SplitN(strings.TrimSuffix(path.Base(u), ".tar.gz"), "-", 3)
	v := f.cols[parts[0]+"."+parts[1]][parts[2]]
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	manifest, _ := json.Marshal(map[string]any{"collection_info": map[string]any{"dependencies": v.deps}})
	for name, body := range map[string]string{"requirements.txt": v.python, "bindep.txt": v.bindep, "MANIFEST.json": string(manifest)} {
		if body == "" {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func mustCore(t *testing.T, s string) pep440.Version {
	t.Helper()
	v, err := pep440.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func one(name string, vs map[string]fakeVersion) *fakeSource {
	return &fakeSource{cols: map[string]map[string]fakeVersion{name: vs}}
}

func TestResolveCollectionsPicksNewestCompatible(t *testing.T) {
	src := one("community.general", map[string]fakeVersion{
		"13.4.0": {requires: ">=2.18"}, "12.0.0": {requires: ">=2.17"}, "11.4.9": {requires: ">=2.15"},
	})
	got, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
		[]CollectionRequest{{Name: "community.general", Constraint: "*", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Version != "11.4.9" || got[0].Server != "galaxy" {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(got[0].URL, "community-general-11.4.9") || got[0].SHA256 == "" {
		t.Errorf("url/sha not filled: %+v", got[0])
	}
}

func TestResolveCollectionsRequiresAnsibleMessage(t *testing.T) {
	src := one("community.proxmox", map[string]fakeVersion{"2.0.0": {requires: ">=2.17"}, "1.0.0": {requires: ">=2.17"}})
	_, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
		[]CollectionRequest{{Name: "community.proxmox", Constraint: "*", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	want := "community.proxmox: every published version needs ansible-core >=2.17"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestResolveCollectionsNoVersionSatisfies(t *testing.T) {
	src := one("a.b", map[string]fakeVersion{"1.0.0": {}})
	_, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
		[]CollectionRequest{{Name: "a.b", Constraint: ">=2", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	want := "no version of a.b satisfies >=2 with ansible-core 2.16.14"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestResolveCollectionsDependencies(t *testing.T) {
	src := &fakeSource{cols: map[string]map[string]fakeVersion{
		"amazon.aws": {"9.5.0": {deps: map[string]string{"community.library_inventory_filtering_v1": ">=1.0.0"}}},
		"community.library_inventory_filtering_v1": {"1.0.0": {}, "1.1.0": {}},
	}}
	got, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
		[]CollectionRequest{{Name: "amazon.aws", Constraint: "9.5.0", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "amazon.aws" || got[1].Name != "community.library_inventory_filtering_v1" {
		t.Fatalf("got %+v", got)
	}
	if got[1].Version != "1.1.0" || !slices.Equal(got[1].RequiredBy, []string{"amazon.aws"}) {
		t.Errorf("dependency: %+v", got[1])
	}
	if !slices.Equal(got[0].RequiredBy, []string{"shale.yml"}) {
		t.Errorf("root requiredBy: %+v", got[0].RequiredBy)
	}
}

func TestResolveCollectionsRechoosesWhenDependencyNarrows(t *testing.T) {
	src := &fakeSource{cols: map[string]map[string]fakeVersion{
		"a.root": {"1.0.0": {deps: map[string]string{"a.lib": "<2"}}},
		"a.lib":  {"1.5.0": {}, "2.0.0": {}},
	}}
	got, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}}, []CollectionRequest{
		{Name: "a.lib", Constraint: "*", RequiredBy: "shale.yml"}, {Name: "a.root", Constraint: "*", RequiredBy: "shale.yml"},
	}, mustCore(t, "2.16.14"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Name != "a.lib" || got[0].Version != "1.5.0" {
		t.Fatalf("a.lib should be re-chosen at 1.5.0: %+v", got)
	}
}

func TestResolveCollectionsNotFoundNamesServers(t *testing.T) {
	hub, gal := one("p.q", nil), one("p.q", nil)
	_, err := ResolveCollections(context.Background(), []NamedSource{{"hub", hub}, {"galaxy", gal}},
		[]CollectionRequest{{Name: "x.y", Constraint: "*", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	want := "collection x.y not found on hub, galaxy"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestResolveCollectionsUsesRequestSource(t *testing.T) {
	hub := one("x.y", map[string]fakeVersion{"1.0.0": {}})
	gal := one("x.y", map[string]fakeVersion{"2.0.0": {}})
	got, err := ResolveCollections(context.Background(), []NamedSource{{"hub", hub}, {"galaxy", gal}},
		[]CollectionRequest{{Name: "x.y", Constraint: "*", Source: "galaxy", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	if err != nil || got[0].Version != "2.0.0" || got[0].Server != "galaxy" {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Without a source the first server that knows the name wins.
	got, err = ResolveCollections(context.Background(), []NamedSource{{"hub", hub}, {"galaxy", gal}},
		[]CollectionRequest{{Name: "x.y", Constraint: "*", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	if err != nil || got[0].Server != "hub" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestResolveCollectionsPrefersExisting(t *testing.T) {
	src := one("ansible.posix", map[string]fakeVersion{"2.2.1": {}, "2.2.2": {}, "3.0.0": {}})
	reqs := []CollectionRequest{{Name: "ansible.posix", Constraint: ">=2,<3", RequiredBy: "shale.yml"}}
	got, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}}, reqs, mustCore(t, "2.16.14"), map[string]Pin{"ansible.posix": {Version: "2.2.1"}})
	if err != nil || got[0].Version != "2.2.1" {
		t.Fatalf("got %+v, %v", got, err)
	}
	got, err = ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}}, reqs, mustCore(t, "2.16.14"), nil)
	if err != nil || got[0].Version != "2.2.2" {
		t.Fatalf("without prefer: %+v, %v", got, err)
	}
}

func TestResolveCollectionsExactPinWithEqualsOperator(t *testing.T) {
	src := one("a.b", map[string]fakeVersion{"1.0.0": {}, "1.1.0": {}})
	got, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
		[]CollectionRequest{{Name: "a.b", Constraint: "==1.0.0", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
	if err != nil || got[0].Version != "1.0.0" {
		t.Fatalf("got %+v, %v", got, err)
	}
	_ = fmt.Sprint
}

// A dependency name served by a hostile or broken Galaxy must not reach a
// URL or a cache path.
func TestResolveCollectionsRejectsBadDependencyNames(t *testing.T) {
	for _, bad := range []string{"../../x.y", "ns.na/me", "NS.name", "ns.na me", "a.b.c", "x.."} {
		src := &fakeSource{cols: map[string]map[string]fakeVersion{
			"a.root": {"1.0.0": {deps: map[string]string{bad: "*"}}},
		}}
		_, err := ResolveCollections(context.Background(), []NamedSource{{"galaxy", src}},
			[]CollectionRequest{{Name: "a.root", Constraint: "*", RequiredBy: "shale.yml"}}, mustCore(t, "2.16.14"), nil)
		if err == nil || !strings.Contains(err.Error(), "invalid collection name") {
			t.Errorf("dependency %q: err = %v", bad, err)
		}
		if n := src.calls.Load(); n != 2 { // root's list and detail only
			t.Errorf("dependency %q: %d Galaxy calls, want 2", bad, n)
		}
	}
}
