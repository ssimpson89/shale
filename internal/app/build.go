package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/ssimpson89/shale/internal/containerfile"
	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// BuildOptions says what to build: the named variants (all when empty) for
// one platform, Platform when set, else this machine's (see Plan). Version,
// when set, replaces shale.yml's version: in the tags. Test runs the image tests
// after each build.
type BuildOptions struct {
	Variants []string
	Platform string
	Version  string
	Test     bool
}

// ErrNoNativePlatform means a default build would produce no images.
var ErrNoNativePlatform = errors.New("nothing was built")

// Check reports an unknown variant, a platform that is not in platforms:, or
// a version that is not a tag. shale build calls it before anything else.
func (o BuildOptions) Check(ws *Workspace) error {
	for _, v := range o.Variants {
		if err := ws.CheckVariant(v); err != nil {
			return err
		}
	}
	all := ws.Platforms()
	if len(all) == 0 {
		return errors.New("no platforms available to build")
	}
	if o.Platform != "" && !slices.Contains(all, o.Platform) {
		return fmt.Errorf("--platform %s is not in platforms: (%s)", o.Platform, strings.Join(all, ", "))
	}
	if o.Version != "" && !spec.ValidTag(o.Version) {
		return fmt.Errorf("--version %q is not a valid image tag: letters, digits and _ . - (not first)", o.Version)
	}
	if o.Platform == "" && !slices.Contains(all, NativePlatform()) {
		return fmt.Errorf("%w for %s. Run on a listed platform (%s) or use %s",
			ErrNoNativePlatform, NativePlatform(), strings.Join(all, ", "), BuildCommand(o.Variants, all[0], o.Version))
	}
	return nil
}

// Platforms is shale.yml's platforms:, or the default when it has none.
func (ws *Workspace) Platforms() []string {
	r, err := ws.File.Merged(ws.File.VariantNames()[0])
	if err != nil {
		return nil
	}
	return r.Platforms
}

// Plan returns the build targets after Check succeeds. Only a default
// build suggests other platforms. An explicit --platform selects just one.
func (o BuildOptions) Plan(ws *Workspace) (variants []string, platform string, skipped []string) {
	variants = o.Variants
	if len(variants) == 0 {
		variants = ws.File.VariantNames()
	}
	platform = o.Platform
	if platform == "" {
		platform = NativePlatform()
		for _, p := range ws.Platforms() {
			if p != platform {
				skipped = append(skipped, p)
			}
		}
	}
	return variants, platform, skipped
}

// BuildError is a build or image test run that failed, for one variant and
// platform.
type BuildError struct {
	Variant, Platform string
	Err               error
}

func (e *BuildError) Error() string { return e.Variant + " " + e.Platform + ": " + e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

// BuildOutput is what one build produced. Checks holds the image test
// results when BuildOptions.Test was set.
type BuildOutput struct {
	Variant, Platform, Tag, ImageID string
	Checks                          []CheckResult
}

// ChecksFailed says whether any image check failed.
func (o *BuildOutput) ChecksFailed() bool {
	return slices.ContainsFunc(o.Checks, func(r CheckResult) bool { return !r.OK })
}

// NativePlatform is the linux platform that matches this machine's
// architecture, which is what containers run here.
func NativePlatform() string { return "linux/" + runtime.GOARCH }

var badNameChars = regexp.MustCompile(`[^a-z0-9_.-]+`)

// ImageName is shale.yml's image, or localhost/shale/<project directory name> when
// it has none.
func ImageName(ws *Workspace) string {
	if ws.File.Image != "" {
		return ws.File.Image
	}
	abs, err := filepath.Abs(ws.Dir)
	if err != nil {
		abs = ws.Dir
	}
	name := strings.Trim(badNameChars.ReplaceAllString(strings.ToLower(filepath.Base(abs)), "-"), "-._")
	if name == "" {
		name = "project"
	}
	return "localhost/shale/" + name
}

// Tag is the reference a build of variant for platform gets:
// <image>:<version> for the variant called default and
// <image>:<version>-<variant> for any other. version is "" for shale.yml's
// version:, which when unset is "dev". A platform that is not this machine's
// adds -<arch>, so each platform built here has its own local tag.
func Tag(ws *Workspace, version, variant, platform string) string {
	tag := imageVersion(ws, version)
	if variant != "default" {
		tag += "-" + variant
	}
	if platform != NativePlatform() {
		_, arch, _ := strings.Cut(platform, "/")
		tag += "-" + arch
	}
	return ImageName(ws) + ":" + tag
}

// imageVersion is flag (--version) when set, else shale.yml's version:, else
// dev.
func imageVersion(ws *Workspace, flag string) string {
	switch {
	case flag != "":
		return flag
	case ws.File.Version != "":
		return ws.File.Version
	}
	return "dev"
}

// EngineSourceText says how the engine was picked, for the line shale build
// prints first.
func EngineSourceText(source string) string {
	switch source {
	case "flag":
		return "by --engine"
	case "env":
		return "by SHALE_ENGINE"
	}
	return "automatically"
}

// RefreshLock makes shale.lock current before a build. It returns nil when
// shale.lock already matches shale.yml. With locked a stale shale.lock is an error.
func RefreshLock(ctx context.Context, ws *Workspace, s Settings, locked bool) (*LockResult, error) {
	stale := lock.Stale(ws.File, ws.Lock)
	if len(stale) == 0 {
		return nil, nil
	}
	if locked {
		return nil, fmt.Errorf("shale.lock %s. --locked (set by CI=true too) does not update shale.lock: run shale check --fix, then commit shale.lock.", stale[0].Message())
	}
	return UpdateLock(ctx, ws, s, resolve.Options{}, false)
}

// Build builds what Plan says, one variant after another, and runs the image
// tests when Test is set. shale.lock must be current (see RefreshLock). done is
// called after each build. Progress and the engine's own output go to
// s.Progress. The first failure stops it, as a *BuildError naming the
// variant and platform.
func Build(ctx context.Context, ws *Workspace, s Settings, o BuildOptions, done func(*BuildOutput)) error {
	if err := o.Check(ws); err != nil {
		return err
	}
	if st := lock.Stale(ws.File, ws.Lock); len(st) > 0 {
		return fmt.Errorf("shale.lock %s; run shale check --fix", st[0].Message())
	}
	variants, platform, _ := o.Plan(ws)
	progress := s.Progress
	if progress == nil {
		progress = io.Discard
	}
	eng, err := pickEngine(ctx, s, progress)
	if err != nil {
		return err
	}
	if ws.File.Image == "" {
		fmt.Fprintf(progress, "shale.yml has no image:, so images are named %s\n", ImageName(ws))
	}
	labels := commonLabels(ws, o.Version)
	for _, v := range variants {
		r, err := ws.File.Merged(v)
		if err != nil {
			return err
		}
		out, err := buildOne(ctx, ws, s, eng, r, platform, o, labels, progress)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &BuildError{Variant: v, Platform: platform, Err: err}
		}
		done(out)
	}
	return nil
}

// buildOne builds and tests one variant for one platform.
func buildOne(ctx context.Context, ws *Workspace, s Settings, eng engine.Engine, r *spec.Merged, platform string, o BuildOptions, labels map[string]string, progress io.Writer) (*BuildOutput, error) {
	line := "building " + r.Name + " for " + platform
	if platform != NativePlatform() {
		line += fmt.Sprintf(" (emulated on this %s host, slower)", runtime.GOARCH)
	}
	fmt.Fprintln(progress, line)
	for _, w := range workdirWarnings(r) {
		fmt.Fprintln(progress, "warning: "+w)
	}
	ctxDir, err := WriteBuildContext(ctx, ws, s, r.Name, platform)
	if err != nil {
		return nil, err
	}
	if ctxDir, err = filepath.Abs(ctxDir); err != nil {
		return nil, err
	}
	vl := ws.Lock.Variants[r.Name]
	labels = maps.Clone(labels)
	labels["org.opencontainers.image.base.name"] = vl.Base.Ref
	labels["org.opencontainers.image.base.digest"] = vl.Base.Platforms[platform]
	if vl.RefreshDate != "" {
		labels["org.opencontainers.image.created"] = vl.RefreshDate + "T00:00:00Z"
	}
	// The base image's own OCI labels describe the base, not this image:
	// blank the ones shale does not set, unless shale.yml sets them.
	for _, k := range baseLabels {
		k = "org.opencontainers.image." + k
		if _, set := labels[k]; !set {
			labels[k] = ""
		}
	}
	for k := range r.Def.Labels {
		if labels[k] == "" {
			delete(labels, k)
		}
	}
	labels["shale.variant"] = r.Name
	labels["shale.ansible-core"] = vl.AnsibleCore
	tag := Tag(ws, o.Version, r.Name, platform)
	id, err := eng.Build(ctx, engine.BuildRequest{
		ContextDir: ctxDir, Containerfile: filepath.Join(ctxDir, "Containerfile"), Tag: tag, Platform: platform, Labels: labels,
	}, progress)
	if err != nil {
		return nil, err
	}
	out := &BuildOutput{Variant: r.Name, Platform: platform, Tag: tag, ImageID: id}
	if o.Test {
		fmt.Fprintf(progress, "testing %s\n", tag)
		out.Checks = checkImage(ctx, eng, tag, filepath.Join(ws.Dir, ".shale"), r, vl)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// workdirWarnings names the files and steps that put something under the
// workdir. Controllers mount the job's own directory over it, so what the
// image has there is hidden when a job runs.
func workdirWarnings(r *spec.Merged) []string {
	wd := r.Def.Options.Workdir
	under := func(p string) bool { return p == wd || strings.HasPrefix(p, strings.TrimSuffix(wd, "/")+"/") }
	why := "controllers mount the job's directory over " + wd + " when a job runs, which hides it"
	var out []string
	for i, f := range r.Def.Files {
		if under(f.Dest) {
			out = append(out, fmt.Sprintf("files[%d] puts %s under the workdir; %s", i, f.Dest, why))
		}
	}
	for _, st := range r.Def.Steps {
		if slices.ContainsFunc(append(slices.Clone([]string(st.Run)), st.Raw...), func(c string) bool { return strings.Contains(c, wd) }) {
			out = append(out, fmt.Sprintf("step %s writes under the workdir %s; %s", st.ID, wd, why))
		}
	}
	return out
}

// baseLabels are the OCI labels a base image may carry that shale blanks.
var baseLabels = []string{"authors", "url", "documentation", "source", "vendor", "licenses", "ref.name", "title", "description", "revision"}

// commonLabels are the OCI labels every image of one shale build run gets: the
// version, the git commit of the project when it is in a git repository
// (with -dirty when the project has uncommitted changes), and the SHA-256
// of shale.lock. buildOne adds created, from the variant's refresh_date, so
// the same shale.lock gives the same labels.
func commonLabels(ws *Workspace, version string) map[string]string {
	l := map[string]string{
		"org.opencontainers.image.version": imageVersion(ws, version),
	}
	if data, err := os.ReadFile(filepath.Join(ws.Dir, "shale.lock")); err == nil {
		sum := sha256.Sum256(data)
		l["shale.lock.sha256"] = hex.EncodeToString(sum[:])
	}
	if out, err := exec.Command("git", "-C", ws.Dir, "rev-parse", "HEAD").Output(); err == nil {
		rev := strings.TrimSpace(string(out))
		if st, err := exec.Command("git", "-C", ws.Dir, "status", "--porcelain", "--", ".").Output(); err == nil && len(bytes.TrimSpace(st)) > 0 {
			rev += "-dirty"
		}
		l["org.opencontainers.image.revision"] = rev
	}
	return l
}

// pickEngine finds the engine and says which one it chose. Settings.Driver,
// when set, replaces detection (tests).
func pickEngine(ctx context.Context, s Settings, progress io.Writer) (engine.Engine, error) {
	if s.Driver != nil {
		return s.Driver, nil
	}
	eng, statuses, err := engine.DetectEnv(ctx, s.Engine, s.EngineSource, engine.Env{DockerHost: s.DockerHost, ContainerHost: s.ContainerHost})
	if err != nil {
		return nil, err
	}
	var chosen engine.Status
	for _, st := range statuses {
		if st.Chosen {
			chosen = st
		}
	}
	fmt.Fprintf(progress, "engine: %s %s (%s, picked %s)\n", chosen.Name, chosen.Version, chosen.Detail, EngineSourceText(chosen.Source))
	return eng, nil
}

// BuildDir is where a variant's build context for a platform lives, relative
// to the project directory.
func BuildDir(ws *Workspace, variant, platform string) string {
	_, arch, _ := strings.Cut(platform, "/")
	return filepath.Join(ws.Dir, ".shale", "build", variant, arch)
}

// WriteBuildContext writes the build context for one variant and platform under
// .shale/build/<variant>/<arch>/ and returns its directory. It needs a fresh
// lock. Collection tarballs missing from the cache are downloaded from the
// server the lock names and checked against the lock's SHA-256.
func WriteBuildContext(ctx context.Context, ws *Workspace, s Settings, variant, platform string) (string, error) {
	r, err := ws.File.Merged(variant)
	if err != nil {
		return "", err
	}
	if !slices.Contains(r.Platforms, platform) {
		return "", fmt.Errorf("variant %s does not build for %s (platforms: %s)", variant, platform, strings.Join(r.Platforms, ", "))
	}
	vl := ws.Lock.Variants[variant]
	if err := fetchCollections(ctx, r, vl.Collections, s); err != nil {
		return "", err
	}
	if err := ensureShaleDir(ws.Dir); err != nil {
		return "", err
	}
	dir := BuildDir(ws, variant, platform)
	err = containerfile.WriteContext(containerfile.Input{Variant: r, Lock: vl, Platform: platform, ProjectDir: ws.Dir, CacheDir: s.CacheDir, Mirrors: s.Mirrors}, dir)
	if err != nil {
		return "", err
	}
	if err := fetchPython(ctx, s, r.Def.Python.Index, vl.Python[platform], filepath.Join(dir, "python")); err != nil {
		return "", err
	}
	return dir, nil
}

// fetchPython puts every file the platform's lock names into dir: from the
// cache when it is there with a locked hash, else downloaded from python.index
// and checked against shale.lock. The build installs from dir alone.
func fetchPython(ctx context.Context, s Settings, index string, pl *lock.PythonLock, dir string) error {
	pins := pl.Pins()
	errs := make([]error, len(pins))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, p := range pins {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			src, err := s.index(index).Fetch(ctx, s.CacheDir, p.Name, p.File, p.Hashes)
			if err == nil {
				err = linkOrCopy(src, filepath.Join(dir, p.File))
			}
			if err != nil {
				errs[i] = fmt.Errorf("python package %s %s: %w", p.Name, p.Version, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// linkOrCopy hard-links src to dest, or copies it where a link cannot be
// made (another filesystem).
func linkOrCopy(src, dest string) error {
	if err := os.Link(src, dest); err == nil || errors.Is(err, os.ErrExist) {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fetchCollections makes sure every locked tarball is in the cache. The
// client checks the SHA-256 and skips a download when the file is already
// right.
func fetchCollections(ctx context.Context, r *spec.Merged, cols []lock.CollectionLock, s Settings) error {
	for _, c := range cols {
		gs, _ := r.Def.ServerNamed(c.Server) // shale.lock is current, so shale.yml still defines it
		if err := s.galaxy(gs).Download(ctx, c.URL, c.SHA256, containerfile.CollectionCachePath(s.CacheDir, c.Name, c.Version)); err != nil {
			return fmt.Errorf("collection %s: %w", c.Name, err)
		}
	}
	return nil
}

// ensureShaleDir creates projectDir/.shale and, when it is absent, writes
// .shale/.gitignore containing "*", so a git add -A never picks up collection
// tarballs or build contexts. An existing .gitignore is left alone.
func ensureShaleDir(projectDir string) error {
	dir := filepath.Join(projectDir, ".shale")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString("*\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
