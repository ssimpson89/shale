package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/ssimpson89/shale/internal/lock"
)

func testImage(t *testing.T, arch, osRelease string, files map[string]string) v1.Image {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(h *tar.Header, body string) {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	add(&tar.Header{Name: "usr/lib/os-release", Mode: 0o644, Size: int64(len(osRelease)), Typeflag: tar.TypeReg}, osRelease)
	add(&tar.Header{Name: "etc/os-release", Typeflag: tar.TypeSymlink, Linkname: "../usr/lib/os-release", Mode: 0o777}, "")
	for p, body := range files {
		add(&tar.Header{Name: p, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}, body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf.OS, cf.Architecture = "linux", arch
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func rocky9Minimal(t *testing.T, arch string) v1.Image {
	return testImage(t, arch, "ID=\"rocky\"\nVERSION_ID=\"9.4\"\n", map[string]string{"usr/bin/microdnf": "x"})
}

func newRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func pushIndex(t *testing.T, host, repo string, imgs map[string]v1.Image) string {
	t.Helper()
	var idx v1.ImageIndex = empty.Index
	for arch, img := range imgs {
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{
			Add:        img,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}},
		})
	}
	ref, err := name.ParseReference(host + "/" + repo + ":latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, idx); err != nil {
		t.Fatal(err)
	}
	d, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

func client(t *testing.T) *Client {
	return &Client{CacheDir: t.TempDir(), Insecure: true}
}

func TestResolveIndex(t *testing.T) {
	host := newRegistry(t)
	amd, arm := rocky9Minimal(t, "amd64"), rocky9Minimal(t, "arm64")
	pushIndex(t, host, "rocky", map[string]v1.Image{"amd64": amd, "arm64": arm})
	got, err := client(t).Resolve(context.Background(), host+"/rocky:latest", []string{"linux/amd64", "linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	for plat, img := range map[string]v1.Image{"linux/amd64": amd, "linux/arm64": arm} {
		d, _ := img.Digest()
		if got.Platforms[plat] != d.String() {
			t.Errorf("%s digest %s, want %s", plat, got.Platforms[plat], d)
		}
	}
	if got.Ref != host+"/rocky:latest" {
		t.Errorf("ref %q", got.Ref)
	}
}

func TestResolveMissingPlatform(t *testing.T) {
	host := newRegistry(t)
	pushIndex(t, host, "rocky", map[string]v1.Image{"amd64": rocky9Minimal(t, "amd64")})
	_, err := client(t).Resolve(context.Background(), host+"/rocky:latest", []string{"linux/amd64", "linux/arm64"})
	if err == nil || !strings.Contains(err.Error(), "linux/arm64") {
		t.Fatalf("want error naming linux/arm64, got %v", err)
	}
}

func TestResolveSingleManifest(t *testing.T) {
	host := newRegistry(t)
	img := rocky9Minimal(t, "arm64")
	ref, _ := name.ParseReference(host + "/single:1")
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	c := client(t)
	got, err := c.Resolve(context.Background(), host+"/single:1", []string{"linux/arm64"})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	if got.Platforms["linux/arm64"] != d.String() {
		t.Errorf("digest %v", got.Platforms)
	}
	if _, err := c.Resolve(context.Background(), host+"/single:1", []string{"linux/amd64"}); err == nil {
		t.Error("want error for platform mismatch")
	}
}

func TestBaseFactsRocky9Minimal(t *testing.T) {
	host := newRegistry(t)
	pushIndex(t, host, "rocky", map[string]v1.Image{"amd64": rocky9Minimal(t, "amd64")})
	c := client(t)
	il, err := c.Resolve(context.Background(), host+"/rocky:latest", []string{"linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	facts, osr, err := c.BaseFacts(context.Background(), il, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	want := lock.BaseFacts{PackageManager: "microdnf", Glibc: "2.34", DefaultPython: "3.9"}
	if facts != want {
		t.Errorf("facts %+v, want %+v", facts, want)
	}
	if osr["ID"] != "rocky" {
		t.Errorf("os-release %v", osr)
	}
	if _, err := os.Stat(c.CacheDir + "/layers"); err != nil {
		t.Errorf("layer cache not used: %v", err)
	}
	// The same digest again is answered from the cache, without the registry.
	il.Ref = "registry.invalid/rocky:latest"
	again, osr, err := c.BaseFacts(context.Background(), il, "linux/amd64")
	if err != nil || again != want || osr["ID"] != "rocky" {
		t.Errorf("cached facts %+v, %v, %v", again, osr, err)
	}
}

func TestBaseFactsUnsupported(t *testing.T) {
	host := newRegistry(t)
	img := testImage(t, "amd64", "ID=\"centos\"\nVERSION_ID=\"7.9\"\n", map[string]string{"usr/bin/microdnf": "x"})
	pushIndex(t, host, "old", map[string]v1.Image{"amd64": img})
	c := client(t)
	il, err := c.Resolve(context.Background(), host+"/old:latest", []string{"linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.BaseFacts(context.Background(), il, "linux/amd64")
	want := "unsupported base " + host + "/old:latest: shale supports EL8, EL9 and EL10 (rpm-based)"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestBaseFactsNoPackageManager(t *testing.T) {
	host := newRegistry(t)
	pushIndex(t, host, "bare", map[string]v1.Image{"amd64": testImage(t, "amd64", "ID=\"rocky\"\nVERSION_ID=\"9.4\"\n", nil)})
	c := client(t)
	il, _ := c.Resolve(context.Background(), host+"/bare:latest", []string{"linux/amd64"})
	if _, _, err := c.BaseFacts(context.Background(), il, "linux/amd64"); err == nil {
		t.Fatal("want error without dnf or microdnf")
	}
}

func TestLiveRocky(t *testing.T) {
	if os.Getenv("SHALE_NETWORK") != "1" {
		t.Skip("set SHALE_NETWORK=1 to pull public images")
	}
	c := &Client{CacheDir: t.TempDir()}
	for _, tc := range []struct {
		ref, pm, glibc string
	}{
		{"rockylinux/rockylinux:10", "dnf", "2.39"},
		{"rockylinux/rockylinux:9-minimal", "microdnf", "2.34"},
	} {
		il, err := c.Resolve(context.Background(), tc.ref, []string{"linux/amd64"})
		if err != nil {
			t.Fatalf("%s: %v", tc.ref, err)
		}
		f, _, err := c.BaseFacts(context.Background(), il, "linux/amd64")
		if err != nil {
			t.Fatalf("%s: %v", tc.ref, err)
		}
		if f.PackageManager != tc.pm || f.Glibc != tc.glibc {
			t.Errorf("%s: %+v", tc.ref, f)
		}
	}
}

func TestMirrors(t *testing.T) {
	m, err := ParseMirrors(" docker.io=art.corp/dockerhub/ , quay.io=art.corp/quay")
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"rockylinux/rockylinux:10":              "art.corp/dockerhub/rockylinux/rockylinux:10",
		"busybox":                               "art.corp/dockerhub/library/busybox",
		"docker.io/library/busybox@sha256:ab":   "art.corp/dockerhub/library/busybox@sha256:ab",
		"index.docker.io/rockylinux/rockylinux": "art.corp/dockerhub/rockylinux/rockylinux",
		"quay.io/ansible/receptor:v1.6.8":       "art.corp/quay/ansible/receptor:v1.6.8",
		"ghcr.io/a/b:1":                         "ghcr.io/a/b:1",
	} {
		if got := m.Apply(in); got != want {
			t.Errorf("Apply(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"docker.io", "docker.io=", "https://docker.io=x", "docker.io=https://x"} {
		if _, err := ParseMirrors(bad); err == nil {
			t.Errorf("ParseMirrors(%q) should fail", bad)
		}
	}
}

// Digests come through the mirror; the lock keeps the canonical ref.
func TestResolveThroughMirror(t *testing.T) {
	host := newRegistry(t)
	amd := rocky9Minimal(t, "amd64")
	pushIndex(t, host, "rockylinux/rockylinux", map[string]v1.Image{"amd64": amd})
	c := client(t)
	c.Mirrors = Mirrors{"docker.io": host}
	got, err := c.Resolve(context.Background(), "rockylinux/rockylinux:latest", []string{"linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := amd.Digest()
	if got.Ref != "rockylinux/rockylinux:latest" || got.Platforms["linux/amd64"] != d.String() {
		t.Errorf("got %+v", got)
	}
	if _, _, err := c.BaseFacts(context.Background(), got, "linux/amd64"); err != nil {
		t.Errorf("base facts through the mirror: %v", err)
	}
}
