package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

// PushOptions says what shale push publishes: the named variants (all when
// empty) at Version (shale.yml's version: when empty). Force lets a version tag
// move to a different image.
//
// Platform and Merge split a push across machines. Platform pushes only that
// platform's images, by digest, and writes a digest file for each into
// DigestDir; Merge reads those files (or directories of them) and writes the
// indexes and tags from the images already in the registry, with no engine.
type PushOptions struct {
	Variants []string
	Version  string
	Force    bool
	Platform string
	Merge    []string
}

// DigestDir is where shale push --platform writes its digest files, relative to
// the project directory.
var DigestDir = filepath.Join(".shale", "push")

// BuildCommand is the shale build command for variants (all when empty) on
// platform, with --version when version is set; --platform is left out for
// this machine's.
func BuildCommand(variants []string, platform, version string) string {
	c := strings.Join(append([]string{"shale build"}, variants...), " ")
	if platform != NativePlatform() {
		c += " --platform " + platform
	}
	if version != "" {
		c += " --version " + version
	}
	return c
}

// part is one platform's image of a variant. img is nil when the image is in
// the registry already (shale push --merge).
type part struct {
	platform string
	img      v1.Image
	desc     v1.Descriptor
}

// release is one variant ready to publish: its per-platform images, the
// index over them and the tags it gets.
type release struct {
	variant string
	parts   []part
	index   rawIndex
	digest  v1.Hash
	tags    []string // the version tag first, then the latest one
}

// Push publishes the images shale build made, without building: every platform
// of each variant by digest, then one index per variant, and only when all of
// that worked, the tags. It refuses, before contacting the registry, when
// there is no version, image: is not a registry, shale.lock is stale, or an
// image is missing or was built from something else; and it refuses to move
// a version tag to a different image unless Force is set. Each pushed digest
// and tag goes to out as a line.
//
// With o.Platform it stops after pushing that platform's images and writes
// their digest files. With o.Merge it starts from the images those files
// name, checked in the registry, and goes on as a plain push does.
func Push(ctx context.Context, ws *Workspace, s Settings, o PushOptions, out io.Writer) error {
	if o.Platform != "" && len(o.Merge) > 0 {
		return errors.New("--platform and --merge do not go together: each machine runs shale push --platform, then one runs shale push --merge with their digest files. Nothing was pushed.")
	}
	for _, v := range o.Variants {
		if err := ws.CheckVariant(v); err != nil {
			return err
		}
	}
	version := imageVersion(ws, o.Version)
	if version == "dev" {
		return errors.New("shale push needs a version: set version: in shale.yml or pass --version (dev is never pushed). Nothing was pushed.")
	}
	if !spec.ValidTag(version) {
		return fmt.Errorf("--version %q is not a valid image tag: letters, digits and _ . - (not first)", version)
	}
	repo, err := pushRepo(ws)
	if err != nil {
		return err
	}
	if st := lock.Stale(ws.File, ws.Lock); len(st) > 0 {
		return fmt.Errorf("shale.lock %s: run shale check --fix and shale build, then shale push. Nothing was pushed.", st[0].Message())
	}
	platforms := ws.Platforms()
	if o.Platform != "" {
		if !slices.Contains(platforms, o.Platform) {
			return fmt.Errorf("--platform %s is not in platforms: (%s). Nothing was pushed.", o.Platform, strings.Join(platforms, ", "))
		}
		platforms = []string{o.Platform}
	}
	progress := s.Progress
	if progress == nil {
		progress = io.Discard
	}
	variants := o.Variants
	if len(variants) == 0 {
		variants = ws.File.VariantNames()
	}
	sum := sha256.Sum256(ws.LockText)
	lockSum := hex.EncodeToString(sum[:])
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain),
		remote.WithTransport(localHTTPOnly{remote.DefaultTransport})}

	if len(o.Merge) > 0 {
		rels, err := registryReleases(ws, repo, o, variants, version, lockSum, opts)
		if err != nil {
			return err
		}
		return publish(repo, version, rels, o.Force, opts, out, progress)
	}

	eng, err := pickEngine(ctx, s, progress)
	if err != nil {
		return err
	}
	if err := ensureShaleDir(ws.Dir); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Join(ws.Dir, ".shale"), "push-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	rels, err := localReleases(ctx, ws, eng, o, variants, platforms, version, lockSum, tmp, progress)
	if err != nil {
		return err
	}
	if o.Platform == "" {
		return publish(repo, version, rels, o.Force, opts, out, progress)
	}

	// One platform: push its images by digest and say where they are.
	dir := filepath.Join(ws.Dir, DigestDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, rel := range rels {
		for _, p := range rel.parts {
			if err := pushImage(repo, p, opts, out); err != nil {
				return fmt.Errorf("push %s %s: %w", rel.variant, p.platform, err)
			}
			file := filepath.Join(dir, rel.variant+"-"+strings.ReplaceAll(p.platform, "/", "-")+".digest")
			if err := os.WriteFile(file, []byte(repo.Digest(p.desc.Digest.String()).String()+"\n"), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(out, "wrote %s\n", file)
		}
	}
	return nil
}

// localReleases reads each variant's images for platforms out of the engine
// and checks they were built from this shale.lock for that variant and version.
// The archives go in tmp.
func localReleases(ctx context.Context, ws *Workspace, eng engine.Engine, o PushOptions, variants, platforms []string, version, lockSum, tmp string, progress io.Writer) ([]*release, error) {
	// Every platform of every variant must be built.
	var missing, fix []string
	for _, p := range platforms {
		var vs []string
		for _, v := range variants {
			r, err := ws.File.Merged(v)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(r.Platforms, p) {
				continue
			}
			tag := Tag(ws, o.Version, v, p)
			ok, err := eng.Has(ctx, tag)
			if err != nil {
				return nil, err
			}
			if !ok {
				missing = append(missing, fmt.Sprintf("%s (%s %s)", tag, v, p))
				vs = append(vs, v)
			}
		}
		if len(vs) > 0 {
			if len(vs) == len(variants) && len(o.Variants) == 0 {
				vs = nil
			}
			fix = append(fix, "  "+BuildCommand(vs, p, o.Version))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("not built yet: %s. shale push publishes what shale build made and does not build. Build them with:\n%s\nNothing was pushed.",
			strings.Join(missing, ", "), strings.Join(fix, "\n"))
	}

	var rels []*release
	var stale []string
	for _, v := range variants {
		r, err := ws.File.Merged(v)
		if err != nil {
			return nil, err
		}
		rel := &release{variant: v}
		for _, p := range r.Platforms {
			if !slices.Contains(platforms, p) {
				continue
			}
			tag := Tag(ws, o.Version, v, p)
			fmt.Fprintf(progress, "reading %s from the engine\n", tag)
			_, arch, _ := strings.Cut(p, "/")
			file := filepath.Join(tmp, v+"-"+arch+".tar")
			if err := eng.Save(ctx, tag, file); err != nil {
				return nil, err
			}
			img, err := tarball.ImageFromPath(file, nil)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", tag, err)
			}
			cfg, err := img.ConfigFile()
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", tag, err)
			}
			if why := staleImage(cfg, v, p, version, lockSum); why != "" {
				stale = append(stale, fmt.Sprintf("%s %s; rebuild it: %s", tag, why, BuildCommand([]string{v}, p, o.Version)))
				continue
			}
			desc, err := partial.Descriptor(img)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", tag, err)
			}
			rel.parts = append(rel.parts, part{platform: p, img: img,
				desc: v1.Descriptor{MediaType: desc.MediaType, Size: desc.Size, Digest: desc.Digest, Platform: cfg.Platform()}})
		}
		if len(rel.parts) > 0 {
			rels = append(rels, rel)
		}
	}
	if len(stale) > 0 {
		return nil, fmt.Errorf("these images were not built from this shale.yml and shale.lock:\n  %s\nNothing was pushed.", strings.Join(stale, "\n  "))
	}
	if len(rels) == 0 {
		return nil, fmt.Errorf("no variant named builds %s. Nothing was pushed.", platforms[0])
	}
	return rels, nil
}

// registryReleases builds each variant from the images that the digest files
// in o.Merge name. Each image is read from the registry and must be one of
// this shale.yml's platforms, built from this shale.lock at this version; every
// platform of every variant needs exactly one.
func registryReleases(ws *Workspace, repo name.Repository, o PushOptions, variants []string, version, lockSum string, opts []remote.Option) ([]*release, error) {
	refs, from, err := readDigestFiles(repo, o.Merge)
	if err != nil {
		return nil, err
	}
	type found struct {
		ref  name.Digest
		desc v1.Descriptor
	}
	have := map[string]found{}   // "variant platform" -> image
	refused := map[string]bool{} // "variant platform" with a bad image
	var bad []string
	for _, ref := range refs {
		desc, err := remote.Get(ref, opts...)
		if err != nil {
			return nil, fmt.Errorf("read %s (%s): %w. Nothing was pushed.", ref, from[ref], err)
		}
		if !desc.MediaType.IsImage() {
			bad = append(bad, fmt.Sprintf("%s (%s) is a %s, not an image", ref, from[ref], desc.MediaType))
			continue
		}
		img, err := desc.Image()
		if err != nil {
			return nil, fmt.Errorf("read %s (%s): %w. Nothing was pushed.", ref, from[ref], err)
		}
		cfg, err := img.ConfigFile()
		if err != nil {
			return nil, fmt.Errorf("read %s (%s): %w. Nothing was pushed.", ref, from[ref], err)
		}
		v, p := cfg.Config.Labels["shale.variant"], cfg.OS+"/"+cfg.Architecture
		vflag := ""
		if o.Version != "" {
			vflag = " --version " + o.Version
		}
		again := fmt.Sprintf("shale build %s --platform %s%s && shale push %s --platform %s%s", v, p, vflag, v, p, vflag)
		if why := staleImage(cfg, v, p, version, lockSum); why != "" {
			bad = append(bad, fmt.Sprintf("%s (%s) %s; on a %s machine: %s", ref, from[ref], why, p, again))
			refused[v+" "+p] = true
			continue
		}
		r, err := ws.File.Merged(v)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s (%s) is variant %q, which shale.yml does not have", ref, from[ref], v))
			continue
		}
		if !slices.Contains(variants, v) {
			continue
		}
		if !slices.Contains(r.Platforms, p) {
			bad = append(bad, fmt.Sprintf("%s (%s) is %s, which variant %s does not build", ref, from[ref], p, v))
			continue
		}
		if f, ok := have[v+" "+p]; ok {
			bad = append(bad, fmt.Sprintf("two images for %s %s: %s (%s) and %s (%s)", v, p, f.ref.DigestStr(), from[f.ref], ref.DigestStr(), from[ref]))
			continue
		}
		have[v+" "+p] = found{ref, v1.Descriptor{MediaType: desc.MediaType, Size: desc.Size, Digest: desc.Digest, Platform: cfg.Platform()}}
	}

	var rels []*release
	for _, v := range variants {
		r, err := ws.File.Merged(v)
		if err != nil {
			return nil, err
		}
		rel := &release{variant: v}
		for _, p := range r.Platforms {
			f, ok := have[v+" "+p]
			if !ok {
				if !refused[v+" "+p] {
					bad = append(bad, fmt.Sprintf("no digest file for %s %s: run shale push %s --platform %s on a %s machine", v, p, v, p, p))
				}
				continue
			}
			rel.parts = append(rel.parts, part{platform: p, desc: f.desc})
		}
		rels = append(rels, rel)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("shale push --merge cannot use these digest files:\n  %s\nNothing was pushed.", strings.Join(bad, "\n  "))
	}
	return rels, nil
}

// readDigestFiles reads the digest files shale push --platform wrote: each
// path is one, or a directory whose *.digest files are read. Each holds one
// image reference by digest in repo. from says which file named each.
func readDigestFiles(repo name.Repository, paths []string) ([]name.Digest, map[name.Digest]string, error) {
	var files []string
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, nil, fmt.Errorf("--merge: %w. Nothing was pushed.", err)
		}
		if !st.IsDir() {
			files = append(files, p)
			continue
		}
		m, err := filepath.Glob(filepath.Join(p, "*.digest"))
		if err != nil {
			return nil, nil, err
		}
		files = append(files, m...)
	}
	var refs []name.Digest
	from := map[name.Digest]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, fmt.Errorf("--merge: %w. Nothing was pushed.", err)
		}
		ref, err := name.NewDigest(strings.TrimSpace(string(data)))
		if err != nil {
			return nil, nil, fmt.Errorf("--merge: %s is not a digest file from shale push --platform: %w. Nothing was pushed.", f, err)
		}
		if ref.Context().Name() != repo.Name() {
			return nil, nil, fmt.Errorf("--merge: %s names %s, not image: %s. Nothing was pushed.", f, ref.Context(), repo)
		}
		ref = repo.Digest(ref.DigestStr())
		if _, ok := from[ref]; !ok {
			refs = append(refs, ref)
			from[ref] = f
		}
	}
	return refs, from, nil
}

// publish writes each variant's index over its parts and then its tags, as
// described at Push: it refuses to move a version tag unless force, pushes
// the parts that have an image by digest, then every index, and only then
// any tag.
func publish(repo name.Repository, version string, rels []*release, force bool, opts []remote.Option, out, progress io.Writer) error {
	for _, rel := range rels {
		list := v1.IndexManifest{SchemaVersion: 2, MediaType: types.DockerManifestList}
		for _, p := range rel.parts {
			list.Manifests = append(list.Manifests, p.desc)
		}
		var err error
		if rel.index, err = json.Marshal(list); err != nil {
			return err
		}
		if rel.digest, _, err = v1.SHA256(bytes.NewReader(rel.index)); err != nil {
			return err
		}
		rel.tags = []string{version, "latest"}
		if rel.variant != "default" {
			rel.tags = []string{version + "-" + rel.variant, "latest-" + rel.variant}
		}
	}

	// A version tag names one image: refuse to move it.
	var moved []string
	for _, rel := range rels {
		ref := repo.Tag(rel.tags[0])
		desc, err := remote.Head(ref, opts...)
		var terr *transport.Error
		if errors.As(err, &terr) && terr.StatusCode == http.StatusNotFound {
			continue
		}
		if err != nil {
			return fmt.Errorf("look up %s: %w. Nothing was pushed.", ref, err)
		}
		if desc.Digest != rel.digest {
			moved = append(moved, fmt.Sprintf("%s is %s; this push would make it %s", ref, desc.Digest, rel.digest))
		}
	}
	if len(moved) > 0 && !force {
		return fmt.Errorf("%s.\nA version tag should always name the same image. rpms are not locked, so a rebuild is a different image even from the same shale.lock: bump version: in shale.yml (or pass --version), or pass --force to move the tag. Nothing was pushed.",
			strings.Join(moved, ";\n"))
	}
	for _, m := range moved {
		fmt.Fprintf(progress, "warning: --force: %s\n", m)
	}

	// Push everything by digest; tag only when all of it is there.
	for _, rel := range rels {
		var plats []string
		for _, p := range rel.parts {
			plats = append(plats, p.platform)
			if p.img == nil {
				continue
			}
			if err := pushImage(repo, p, opts, out); err != nil {
				return fmt.Errorf("push %s %s: %w. No tag was written.", rel.variant, p.platform, err)
			}
		}
		if err := remote.Put(repo.Digest(rel.digest.String()), rel.index, opts...); err != nil {
			return fmt.Errorf("push the %s index: %w. No tag was written.", rel.variant, err)
		}
		fmt.Fprintf(out, "pushed %s@%s (%s index: %s)\n", repo, rel.digest, rel.variant, strings.Join(plats, ", "))
	}
	var written []string
	for _, rel := range rels {
		for _, t := range rel.tags {
			if err := remote.Tag(repo.Tag(t), rel.index, opts...); err != nil {
				done := "no tag was written"
				if len(written) > 0 {
					done = "tags written: " + strings.Join(written, ", ")
				}
				return fmt.Errorf("tag %s: %w (%s)", repo.Tag(t), err, done)
			}
			written = append(written, repo.Tag(t).String())
		}
		fmt.Fprintf(out, "tagged %s, %s -> %s\n", repo.Tag(rel.tags[0]), rel.tags[1], rel.digest)
	}
	return nil
}

// pushImage pushes p's image to repo by digest, with no tag.
func pushImage(repo name.Repository, p part, opts []remote.Option, out io.Writer) error {
	if err := remote.Write(repo.Digest(p.desc.Digest.String()), p.img, opts...); err != nil {
		return err
	}
	fmt.Fprintf(out, "pushed %s@%s (%s)\n", repo, p.desc.Digest, p.platform)
	return nil
}

// pushRepo is image: as a registry repository. Without image:, or with a
// localhost/ name (no port, so no registry), the images are local only.
func pushRepo(ws *Workspace) (name.Repository, error) {
	if ws.File.Image == "" {
		return name.Repository{}, fmt.Errorf("shale.yml has no image:, so the images are named %s, which is local only: set image: to the repository to push to, for example ghcr.io/you/my-ee. Nothing was pushed.", ImageName(ws))
	}
	repo, err := name.NewRepository(ws.File.Image)
	if err != nil {
		return name.Repository{}, fmt.Errorf("image: %s: %w", ws.File.Image, err)
	}
	if repo.RegistryStr() == "localhost" {
		return name.Repository{}, fmt.Errorf("image: %s is a local name (localhost with no port is not a registry): set image: to the repository to push to, for example ghcr.io/you/my-ee. Nothing was pushed.", ws.File.Image)
	}
	return repo, nil
}

// staleImage says why a local image is not the one shale build would make for
// variant, platform and version from the shale.lock with SHA-256 lockSum, or ""
// when it is.
func staleImage(cfg *v1.ConfigFile, variant, platform, version, lockSum string) string {
	l := cfg.Config.Labels
	switch {
	case cfg.OS+"/"+cfg.Architecture != platform:
		return "is " + cfg.OS + "/" + cfg.Architecture
	case l["shale.lock.sha256"] != lockSum:
		return "was built from another shale.lock"
	case l["shale.variant"] != variant:
		return fmt.Sprintf("is variant %q", l["shale.variant"])
	case l["org.opencontainers.image.version"] != version:
		return fmt.Sprintf("is version %q", l["org.opencontainers.image.version"])
	}
	return ""
}

// rawIndex is a manifest list as shale pushes it. shale writes it itself, so it
// has only what a manifest list should: each image's media type, size, digest
// and platform (ggcr's own index adds an artifactType).
type rawIndex []byte

func (r rawIndex) RawManifest() ([]byte, error)        { return r, nil }
func (r rawIndex) MediaType() (types.MediaType, error) { return types.DockerManifestList, nil }

// localHTTPOnly refuses plain http to anything but this machine. ggcr falls
// back to http for private (RFC 1918) addresses too; shale does not.
type localHTTPOnly struct{ http.RoundTripper }

func (t localHTTPOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if h := r.URL.Hostname(); r.URL.Scheme != "https" && h != "localhost" && !net.ParseIP(h).IsLoopback() {
		return nil, fmt.Errorf("shale uses plain http only for a registry on localhost or 127.0.0.1, not %s", r.URL.Host)
	}
	return t.RoundTripper.RoundTrip(r)
}
