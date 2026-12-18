// Package registry talks to OCI registries directly (no container engine) to
// pin image digests and read files out of image filesystems.
package registry

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/cache"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/ssimpson89/shale/internal/lock"
)

// Client reads from registries. The zero value works: anonymous plus
// default keychain credentials, no layer cache.
type Client struct {
	CacheDir string         // layers are cached under <CacheDir>/layers
	Keychain authn.Keychain // default authn.DefaultKeychain
	Insecure bool           // allow plain HTTP registries (tests only)
	Mirrors  Mirrors        // where images are pulled from instead
}

func (c *Client) nameOpts() []name.Option {
	if c.Insecure {
		return []name.Option{name.Insecure}
	}
	return nil
}

func (c *Client) remoteOpts(ctx context.Context) []remote.Option {
	kc := c.Keychain
	if kc == nil {
		kc = authn.DefaultKeychain
	}
	return []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(kc)}
}

// Resolve pins ref. For an index, every requested platform must be present;
// a single manifest is accepted when its config platform is the only
// requested platform.
func (c *Client) Resolve(ctx context.Context, ref string, platforms []string) (lock.ImageLock, error) {
	r, err := name.ParseReference(c.Mirrors.Apply(ref), c.nameOpts()...)
	if err != nil {
		return lock.ImageLock{}, fmt.Errorf("parse image %q: %w", ref, err)
	}
	desc, err := remote.Get(r, c.remoteOpts(ctx)...)
	if err != nil {
		return lock.ImageLock{}, fmt.Errorf("resolve %s: %w", r, err)
	}
	out := lock.ImageLock{Ref: ref, Platforms: map[string]string{}}
	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return out, fmt.Errorf("resolve %s: %w", ref, err)
		}
		im, err := idx.IndexManifest()
		if err != nil {
			return out, fmt.Errorf("resolve %s: %w", ref, err)
		}
		have := map[string]string{}
		for _, m := range im.Manifests {
			if m.Platform != nil && m.Platform.OS != "" {
				have[m.Platform.OS+"/"+m.Platform.Architecture] = m.Digest.String()
			}
		}
		for _, p := range platforms {
			d, ok := have[p]
			if !ok {
				return out, fmt.Errorf("%s has no manifest for platform %s", ref, p)
			}
			out.Platforms[p] = d
		}
		return out, nil
	}
	img, err := desc.Image()
	if err != nil {
		return out, fmt.Errorf("resolve %s: %w", ref, err)
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return out, fmt.Errorf("resolve %s: %w", ref, err)
	}
	got := cf.OS + "/" + cf.Architecture
	if len(platforms) != 1 || platforms[0] != got {
		return out, fmt.Errorf("%s is a single-platform image (%s) but %s was requested", ref, got, strings.Join(platforms, ", "))
	}
	out.Platforms[got] = desc.Digest.String()
	return out, nil
}

// ReadFiles returns the contents of paths in the flattened filesystem of
// ref (repo@sha256:<manifest>). One level of symlink is followed for each
// requested path. exists is true for any entry, including symlinks.
func (c *Client) ReadFiles(ctx context.Context, ref string, paths []string) (map[string][]byte, map[string]bool, error) {
	r, err := name.ParseReference(c.Mirrors.Apply(ref), c.nameOpts()...)
	if err != nil {
		return nil, nil, fmt.Errorf("parse image %q: %w", ref, err)
	}
	img, err := remote.Image(r, c.remoteOpts(ctx)...)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch %s: %w", ref, err)
	}
	if c.CacheDir != "" {
		img = cache.Image(img, cache.NewFilesystemCache(filepath.Join(c.CacheDir, "layers")))
	}

	want := map[string]string{} // requested path -> clean name
	for _, p := range paths {
		want[p] = clean(p)
	}
	links := map[string]string{} // clean name -> resolved target
	exists := map[string]bool{}
	// Pass 1: entry existence and symlink targets.
	if err := walk(img, func(h *tar.Header, _ io.Reader) error {
		n := clean(h.Name)
		for p, w := range want {
			if w != n {
				continue
			}
			exists[p] = true
			if h.Typeflag == tar.TypeSymlink {
				links[n] = linkTarget(n, h.Linkname)
			}
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", ref, err)
	}
	need := map[string]bool{}
	for _, w := range want {
		need[w] = true
	}
	for _, t := range links {
		need[t] = true
	}
	// Pass 2: contents of requested files and symlink targets.
	data := map[string][]byte{}
	if err := walk(img, func(h *tar.Header, tr io.Reader) error {
		n := clean(h.Name)
		if h.Typeflag != tar.TypeReg || !need[n] {
			return nil
		}
		b, err := io.ReadAll(tr)
		data[n] = b
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", ref, err)
	}
	contents := map[string][]byte{}
	for p, w := range want {
		if t, ok := links[w]; ok {
			w = t
		}
		if b, ok := data[w]; ok {
			contents[p] = b
		}
	}
	return contents, exists, nil
}

func walk(img v1.Image, fn func(*tar.Header, io.Reader) error) error {
	rc := mutate.Extract(img)
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(h, tr); err != nil {
			return err
		}
	}
}

func clean(p string) string {
	return strings.TrimPrefix(path.Clean("/"+p), "/")
}

func linkTarget(link, target string) string {
	if strings.HasPrefix(target, "/") {
		return clean(target)
	}
	return clean(path.Join(path.Dir(link), target))
}
