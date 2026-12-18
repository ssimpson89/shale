package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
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
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/ssimpson89/shale/internal/lock"
)

// localImages is a fake engine holding images by tag.
type localImages struct {
	scriptedEngine
	images map[string]v1.Image
}

func (e localImages) Has(_ context.Context, tag string) (bool, error) {
	_, ok := e.images[tag]
	return ok, nil
}

func (e localImages) Save(_ context.Context, tag, file string) error {
	ref, err := name.ParseReference(tag)
	if err != nil {
		return err
	}
	return tarball.WriteToFile(file, ref, e.images[tag])
}

// pushRegistry is an in-memory registry on 127.0.0.1. When failIndex is n > 0,
// the n-th manifest list upload is rejected.
func pushRegistry(t *testing.T, failIndex int32) string {
	t.Helper()
	reg := registry.New()
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failIndex > 0 && r.Method == http.MethodPut && r.Header.Get("Content-Type") == string(types.DockerManifestList) && lists.Add(1) == failIndex {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

const pushPlatforms = "[linux/amd64, linux/arm64]"

// pushWorkspace is a project with two variants for two platforms, a fresh
// shale.lock, and image: on host.
func pushWorkspace(t *testing.T, image, version string) *Workspace {
	t.Helper()
	y := "schema: shale/v1\nplatforms: " + pushPlatforms + "\nbase: {image: rockylinux/rockylinux:9}\nansible_core: \">=2.20\"\nvariants:\n  default: {}\n  legacy: {}\n"
	if image != "" {
		y = "image: " + image + "\n" + y
	}
	if version != "" {
		y = "version: " + version + "\n" + y
	}
	ws := open(t, y)
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}}
	for _, v := range ws.File.VariantNames() {
		r, err := ws.File.Merged(v)
		if err != nil {
			t.Fatal(err)
		}
		vl := &lock.VariantLock{InputsHash: lock.InputsHash(r), Python: map[string]*lock.PythonLock{}}
		for _, p := range r.Platforms {
			vl.Python[p] = testPython()
		}
		ws.Lock.Variants[v] = vl
	}
	data, err := lock.Encode(ws.Lock)
	if err != nil {
		t.Fatal(err)
	}
	ws.LockText = data
	return ws
}

// builtImage is an image like shale build makes of variant for platform.
func builtImage(t *testing.T, ws *Workspace, variant, platform, version string) v1.Image {
	t.Helper()
	img, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture, _ = strings.Cut(platform, "/")
	if cfg.Architecture == "arm64" {
		cfg.Variant = "v8"
	}
	sum := sha256.Sum256(ws.LockText)
	cfg.Config.Labels = map[string]string{"shale.lock.sha256": hex.EncodeToString(sum[:]), "shale.variant": variant, "org.opencontainers.image.version": version}
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// allBuilt is every variant and platform of ws built at version.
func allBuilt(t *testing.T, ws *Workspace, version string) localImages {
	e := localImages{images: map[string]v1.Image{}}
	for _, v := range ws.File.VariantNames() {
		for _, p := range ws.Platforms() {
			e.images[Tag(ws, "", v, p)] = builtImage(t, ws, v, p, version)
		}
	}
	return e
}

func push(t *testing.T, ws *Workspace, e localImages, o PushOptions) (string, error) {
	t.Helper()
	var out strings.Builder
	err := Push(t.Context(), ws, Settings{Driver: e}, o, &out)
	return out.String(), err
}

// tags is what the registry has under host/ee: tag -> digest.
func tags(t *testing.T, repo string) map[string]string {
	t.Helper()
	r, err := name.NewRepository(repo)
	if err != nil {
		t.Fatal(err)
	}
	list, err := remote.List(r)
	if err != nil {
		var terr *transport.Error
		if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
			return map[string]string{}
		}
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, tag := range list {
		d, err := remote.Head(r.Tag(tag))
		if err != nil {
			t.Fatal(err)
		}
		out[tag] = d.Digest.String()
	}
	return out
}

func TestPushRefusesBeforeTheRegistry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	host := pushRegistry(t, 0)
	repo := host + "/ee"
	stale := func(ws *Workspace) localImages {
		e := allBuilt(t, ws, "0.1.0")
		e.images[Tag(ws, "", "legacy", "linux/amd64")] = builtImage(t, ws, "legacy", "linux/amd64", "0.0.9")
		return e
	}
	missing := func(ws *Workspace) localImages {
		e := allBuilt(t, ws, "0.1.0")
		delete(e.images, Tag(ws, "", "legacy", "linux/amd64"))
		return e
	}
	otherLock := func(ws *Workspace) localImages {
		e := allBuilt(t, ws, "0.1.0")
		ws.LockText = append(ws.LockText, '\n')
		return e
	}
	tests := []struct {
		name, image, version string
		images               func(*Workspace) localImages
		want                 []string
	}{
		{"no version", repo, "", nil, []string{"shale push needs a version", "dev is never pushed"}},
		{"no image", "", "0.1.0", nil, []string{"shale.yml has no image:", "local only"}},
		{"default name", "localhost/shale/x", "0.1.0", nil, []string{"localhost/shale/x is a local name"}},
		{"missing platform", repo, "0.1.0", missing, []string{"not built yet: " + repo + ":0.1.0-legacy", "  " + BuildCommand([]string{"legacy"}, "linux/amd64", "")}},
		{"stale version label", repo, "0.1.0", stale, []string{`is version "0.0.9"; rebuild it: ` + BuildCommand([]string{"legacy"}, "linux/amd64", "")}},
		{"other shale.lock", repo, "0.1.0", otherLock, []string{"was built from another shale.lock"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := pushWorkspace(t, tt.image, tt.version)
			e := localImages{}
			if tt.images != nil {
				e = tt.images(ws)
			}
			_, err := push(t, ws, e, PushOptions{})
			if err == nil {
				t.Fatal("pushed")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not say %q", err, w)
				}
			}
			if !strings.Contains(err.Error(), "Nothing was pushed.") {
				t.Errorf("error %q does not say nothing was pushed", err)
			}
		})
	}
	r, _ := name.NewRegistry(host)
	if repos, err := remote.Catalog(t.Context(), r); err != nil || len(repos) != 0 {
		t.Errorf("registry has %v (%v), want nothing", repos, err)
	}
}

func TestPushPublishesIndexesThenTags(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 0) + "/ee"
	ws := pushWorkspace(t, repo, "0.1.0")
	e := allBuilt(t, ws, "0.1.0")
	out, err := push(t, ws, e, PushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := tags(t, repo)
	for _, v := range []string{"default", "legacy"} {
		tag, latest := "0.1.0", "latest"
		if v != "default" {
			tag, latest = "0.1.0-legacy", "latest-legacy"
		}
		d := got[tag]
		if d == "" || got[latest] != d {
			t.Fatalf("tags %v", got)
		}
		if !strings.Contains(out, "tagged "+repo+":"+tag+", "+latest+" -> "+d+"\n") {
			t.Errorf("output %q has no tagged line for %s", out, v)
		}
		ref, _ := name.ParseReference(repo + "@" + d)
		idx, err := remote.Index(ref)
		if err != nil {
			t.Fatal(err)
		}
		if raw, _ := idx.RawManifest(); strings.Contains(string(raw), "artifactType") {
			t.Errorf("index %s", raw)
		}
		if mt, _ := idx.MediaType(); mt != types.DockerManifestList {
			t.Errorf("index media type %s", mt)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			t.Fatal(err)
		}
		var plats []string
		for _, m := range im.Manifests {
			plats = append(plats, m.Platform.String())
			local, _ := e.images[Tag(ws, "", v, m.Platform.OS+"/"+m.Platform.Architecture)].Digest()
			if m.Digest != local {
				t.Errorf("%s %s: index has %s, local image is %s", v, m.Platform, m.Digest, local)
			}
			if !strings.Contains(out, "pushed "+repo+"@"+m.Digest.String()+" (") {
				t.Errorf("output %q has no pushed line for %s", out, m.Digest)
			}
		}
		if want := []string{"linux/amd64", "linux/arm64/v8"}; !slices.Equal(plats, want) {
			t.Errorf("%s index platforms %v, want %v", v, plats, want)
		}
	}
	if len(got) != 4 {
		t.Errorf("tags %v: want only the version and latest tags", got)
	}

	// The same images again: nothing changes.
	if _, err := push(t, ws, e, PushOptions{}); err != nil {
		t.Fatalf("second push: %v", err)
	}
	if again := tags(t, repo); !maps.Equal(again, got) {
		t.Errorf("tags moved: %v -> %v", got, again)
	}
}

func TestPushRefusesToMoveAVersionTag(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 0) + "/ee"
	ws := pushWorkspace(t, repo, "0.1.0")
	if _, err := push(t, ws, allBuilt(t, ws, "0.1.0"), PushOptions{}); err != nil {
		t.Fatal(err)
	}
	before := tags(t, repo)
	rebuilt := allBuilt(t, ws, "0.1.0")
	_, err := push(t, ws, rebuilt, PushOptions{})
	if err == nil || !strings.Contains(err.Error(), repo+":0.1.0 is "+before["0.1.0"]) || !strings.Contains(err.Error(), "rpms are not locked") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if now := tags(t, repo); !maps.Equal(now, before) {
		t.Errorf("tags moved without --force: %v -> %v", before, now)
	}
	if _, err := push(t, ws, rebuilt, PushOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if now := tags(t, repo); now["0.1.0"] == before["0.1.0"] || now["latest-legacy"] == before["latest-legacy"] {
		t.Errorf("--force did not move the tags: %v", now)
	}
}

func TestPushTagsNothingWhenAPushFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 2) + "/ee" // the legacy index upload fails
	ws := pushWorkspace(t, repo, "0.1.0")
	out, err := push(t, ws, allBuilt(t, ws, "0.1.0"), PushOptions{})
	if err == nil || !strings.Contains(err.Error(), "push the legacy index") || !strings.Contains(err.Error(), "No tag was written.") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out, "tagged") {
		t.Errorf("output %q", out)
	}
	if got := tags(t, repo); len(got) != 0 {
		t.Errorf("tags %v, want none", got)
	}
}

func TestPushVersionFlagAndOneVariant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 0) + "/ee"
	ws := pushWorkspace(t, repo, "")
	e := localImages{images: map[string]v1.Image{}}
	for _, p := range ws.Platforms() {
		e.images[Tag(ws, "2.0.0", "legacy", p)] = builtImage(t, ws, "legacy", p, "2.0.0")
	}
	if _, err := push(t, ws, e, PushOptions{Variants: []string{"legacy"}, Version: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	if got := tags(t, repo); len(got) != 2 || got["2.0.0-legacy"] == "" || got["latest-legacy"] != got["2.0.0-legacy"] {
		t.Errorf("tags %v", got)
	}
	if _, err := push(t, ws, e, PushOptions{Variants: []string{"nope"}, Version: "2.0.0"}); !errors.Is(err, ErrUnknownVariant) {
		t.Errorf("unknown variant: %v", err)
	}
}

func TestPlainHTTPOnlyToThisMachine(t *testing.T) {
	rt := localHTTPOnly{http.DefaultTransport}
	req, _ := http.NewRequest(http.MethodGet, "http://10.1.2.3:5000/v2/", nil)
	if _, err := rt.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "plain http only for a registry on localhost") {
		t.Errorf("err = %v", err)
	}
}

// pushEachPlatform runs shale push --platform for every platform of ws, as one
// CI runner per architecture would, and returns the digest file directory.
func pushEachPlatform(t *testing.T, ws *Workspace, e localImages, version string) string {
	t.Helper()
	for _, p := range ws.Platforms() {
		out, err := push(t, ws, e, PushOptions{Platform: p, Version: version})
		if err != nil {
			t.Fatalf("--platform %s: %v", p, err)
		}
		for _, v := range ws.File.VariantNames() {
			file := filepath.Join(ws.Dir, DigestDir, v+"-"+strings.ReplaceAll(p, "/", "-")+".digest")
			if !strings.Contains(out, "wrote "+file+"\n") {
				t.Errorf("output %q does not name %s", out, file)
			}
			d, _ := e.images[Tag(ws, version, v, p)].Digest()
			if data, err := os.ReadFile(file); err != nil || string(data) != ws.File.Image+"@"+d.String()+"\n" {
				t.Errorf("%s: %q, %v", file, data, err)
			}
		}
	}
	return filepath.Join(ws.Dir, DigestDir)
}

// merge runs shale push --merge with an engine that has no images, so it fails
// if merge uses the engine at all.
func merge(t *testing.T, ws *Workspace, o PushOptions, paths ...string) (string, error) {
	t.Helper()
	o.Merge = paths
	var out strings.Builder
	err := Push(t.Context(), ws, Settings{Driver: localImages{}}, o, &out)
	return out.String(), err
}

func TestPushPlatformThenMerge(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 0) + "/ee"
	ws := pushWorkspace(t, repo, "0.1.0")
	e := allBuilt(t, ws, "0.1.0")
	dir := pushEachPlatform(t, ws, e, "")
	if got := tags(t, repo); len(got) != 0 {
		t.Fatalf("--platform tagged %v", got)
	}
	out, err := merge(t, ws, PushOptions{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	got := tags(t, repo)
	if len(got) != 4 || !strings.Contains(out, "tagged "+repo+":0.1.0-legacy, latest-legacy -> "+got["0.1.0-legacy"]) {
		t.Fatalf("tags %v, output %q", got, out)
	}

	// The same images pushed from one machine give the same indexes.
	plainRepo := pushRegistry(t, 0) + "/ee"
	plain := pushWorkspace(t, plainRepo, "0.1.0")
	plain.LockText = ws.LockText
	same := localImages{images: map[string]v1.Image{}}
	for tag, img := range e.images {
		same.images[plainRepo+strings.TrimPrefix(tag, repo)] = img
	}
	if _, err := push(t, plain, same, PushOptions{}); err != nil {
		t.Fatal(err)
	}
	if p := tags(t, plainRepo); !maps.Equal(p, got) {
		t.Errorf("plain push %v, --platform and --merge %v", p, got)
	}

	// Merging again changes nothing.
	if _, err := merge(t, ws, PushOptions{}, dir); err != nil {
		t.Fatalf("second merge: %v", err)
	}
	if again := tags(t, repo); !maps.Equal(again, got) {
		t.Errorf("tags moved: %v -> %v", got, again)
	}
}

func TestPushMergeRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tests := []struct {
		name    string
		version string
		setup   func(t *testing.T, ws *Workspace, dir string) []string // returns --merge paths
		want    []string
	}{
		{"missing platform", "", func(t *testing.T, ws *Workspace, dir string) []string {
			os.Remove(filepath.Join(dir, "legacy-linux-amd64.digest"))
			return []string{dir}
		}, []string{"no digest file for legacy linux/amd64: run shale push legacy --platform linux/amd64 on a linux/amd64 machine"}},
		{"stale runner", "", func(t *testing.T, ws *Workspace, dir string) []string {
			ws.LockText = append(ws.LockText, '\n')
			return []string{dir}
		}, []string{"was built from another shale.lock; on a linux/amd64 machine: shale build default --platform linux/amd64 && shale push default --platform linux/amd64"}},
		{"other version", "0.2.0", func(t *testing.T, ws *Workspace, dir string) []string {
			return []string{dir}
		}, []string{`is version "0.1.0"`}},
		{"two images for one platform", "", func(t *testing.T, ws *Workspace, dir string) []string {
			other := t.TempDir()
			data, _ := os.ReadFile(filepath.Join(dir, "default-linux-amd64.digest"))
			os.WriteFile(filepath.Join(other, "old.digest"), data, 0o644)
			e := localImages{images: map[string]v1.Image{Tag(ws, "", "default", "linux/amd64"): builtImage(t, ws, "default", "linux/amd64", "0.1.0")}}
			if _, err := push(t, ws, e, PushOptions{Platform: "linux/amd64", Variants: []string{"default"}}); err != nil {
				t.Fatal(err)
			}
			return []string{dir, other}
		}, []string{"two images for default linux/amd64"}},
		{"another repository", "", func(t *testing.T, ws *Workspace, dir string) []string {
			os.WriteFile(filepath.Join(dir, "x.digest"), []byte("example.com/other@sha256:"+strings.Repeat("a", 64)+"\n"), 0o644)
			return []string{dir}
		}, []string{"names example.com/other, not image: "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := pushRegistry(t, 0) + "/ee"
			ws := pushWorkspace(t, repo, "0.1.0")
			dir := pushEachPlatform(t, ws, allBuilt(t, ws, "0.1.0"), "")
			paths := tt.setup(t, ws, dir)
			_, err := merge(t, ws, PushOptions{Version: tt.version}, paths...)
			if err == nil {
				t.Fatal("merged")
			}
			for _, w := range append(tt.want, "Nothing was pushed.") {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not say %q", err, w)
				}
			}
			if tt.name != "missing platform" && strings.Contains(err.Error(), "no digest file") {
				t.Errorf("error %q calls a refused image missing too", err)
			}
			if got := tags(t, repo); len(got) != 0 {
				t.Errorf("tags %v, want none", got)
			}
		})
	}
}

func TestPushMergeRefusesToMoveAVersionTag(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := pushRegistry(t, 0) + "/ee"
	ws := pushWorkspace(t, repo, "0.1.0")
	if _, err := push(t, ws, allBuilt(t, ws, "0.1.0"), PushOptions{}); err != nil {
		t.Fatal(err)
	}
	before := tags(t, repo)
	dir := pushEachPlatform(t, ws, allBuilt(t, ws, "0.1.0"), "")
	_, err := merge(t, ws, PushOptions{}, dir)
	if err == nil || !strings.Contains(err.Error(), repo+":0.1.0 is "+before["0.1.0"]) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if now := tags(t, repo); !maps.Equal(now, before) {
		t.Errorf("tags moved without --force: %v -> %v", before, now)
	}
	if _, err := merge(t, ws, PushOptions{Force: true}, dir); err != nil {
		t.Fatal(err)
	}
	if now := tags(t, repo); now["0.1.0"] == before["0.1.0"] {
		t.Errorf("--force did not move the tags: %v", now)
	}
}

func TestPushPlatformAndMergeTogether(t *testing.T) {
	ws := pushWorkspace(t, "localhost:1/ee", "0.1.0")
	_, err := push(t, ws, localImages{}, PushOptions{Platform: "linux/amd64", Merge: []string{"x"}})
	if err == nil || !strings.Contains(err.Error(), "--platform and --merge do not go together") {
		t.Errorf("err = %v", err)
	}
}

func TestPushPlatformNotInPlatforms(t *testing.T) {
	ws := pushWorkspace(t, "localhost:1/ee", "0.1.0")
	_, err := push(t, ws, localImages{}, PushOptions{Platform: "linux/s390x"})
	if err == nil || !strings.Contains(err.Error(), "--platform linux/s390x is not in platforms:") {
		t.Errorf("err = %v", err)
	}
}
