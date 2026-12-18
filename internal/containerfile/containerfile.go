// Package containerfile writes the build context for one variant and platform: a
// plain multi-stage Containerfile plus the files it copies in.
package containerfile

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/spec"
)

// Baseline is what every image gets besides shale.yml's packages, because a
// controller's jobs need it: ssh and ssh-agent (ansible-runner runs a job
// that has a machine credential under ssh-agent, and most jobs ssh to their
// hosts) and git (project and collection sync).
var Baseline = []string{"git-core", "openssh-clients"}

// entrypoint is the image's entrypoint script: it gives an arbitrary uid a
// passwd entry and a writable HOME, then runs the command.
//
//go:embed assets/entrypoint
var entrypoint []byte

// Input is everything one rendering needs.
type Input struct {
	Variant    *spec.Merged
	Lock       *lock.VariantLock
	Platform   string
	ProjectDir string // where files[].src and repos[].file are read from
	CacheDir   string // where shale cached the collection tarballs
	Mirrors    registry.Mirrors
}

type stage struct {
	Name, From, Comment string
	Instrs              []string
}

// Paths and package names are written as they are:
// spec.Validate only lets plain ones through, so none needs quoting.

// dq quotes s as a Containerfile double-quoted value. A dollar sign is
// escaped so the value is literal.
func dq(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(s) + `"`
}

// run joins commands into one RUN instruction, after any mount flags.
func run(mounts []string, cmds ...string) string {
	parts := append(append([]string{}, mounts...), strings.Join(cmds, " && \\\n    "))
	return "RUN " + strings.Join(parts, " \\\n    ")
}

// imageRef returns repo@digest for img on platform, through the registry's
// mirror when there is one. A short Docker Hub name is qualified so every
// engine resolves it the same way.
func imageRef(img lock.ImageLock, platform string, mirrors registry.Mirrors) string {
	ref, _, _ := strings.Cut(img.Ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return mirrors.Apply(registry.Qualify(ref)) + "@" + img.Platforms[platform]
}

type builder struct {
	in      Input
	def     spec.Definition
	pm      string // /usr/bin/dnf
	pmOpts  string
	refresh string
	py      string // interpreter path
	workdir string
	pyLock  *lock.PythonLock
	pip     string // runs the locked pip wheel: <py> /tmp/python/pip-...whl/pip
}

// pipCommand runs pip straight from its locked wheel, which pip supports
// ("python pip-*.whl/pip install ..."), so no pip comes from the network or
// from the base image. "" when the lock has no pip wheel.
func pipCommand(py string, pl *lock.PythonLock) string {
	for _, p := range pl.Wheels {
		if strings.EqualFold(p.Name, "pip") {
			return py + " /tmp/python/" + p.File + "/pip"
		}
	}
	return ""
}

// pipOffline goes on every pip command shale runs: pip sees only the files shale
// downloaded and checked on the host, never an index.
const pipOffline = " --no-index --no-deps --no-cache-dir --disable-pip-version-check"

// render returns the Containerfile text for in. It reads nothing from
// disk. shale.yml was validated when it was opened and shale.lock is current, so
// neither is checked again here.
func render(in Input) ([]byte, error) {
	def := in.Variant.Def
	b := &builder{in: in, def: def, py: def.Python.Interpreter.Path, workdir: def.Options.Workdir, refresh: "none"}
	pmName := in.Lock.BaseFacts.PackageManager
	if pmName == "microdnf" {
		// ansible-builder's install-from-bindep sets these for microdnf only.
		b.pmOpts = " --nodocs --setopt install_weak_deps=0"
	}
	b.pm = "/usr/bin/" + pmName
	if d := in.Lock.RefreshDate; d != "" {
		b.refresh = d
	}
	b.pyLock = in.Lock.Python[in.Platform]
	if b.pip = pipCommand(b.py, b.pyLock); b.pip == "" {
		return nil, fmt.Errorf("shale.lock has no pip wheel for %s; run shale check --fix", in.Platform)
	}

	var stages []stage
	add := func(s stage) { stages = append(stages, s) }

	if def.Receptor.Version != "" {
		add(stage{Name: "receptor", From: imageRef(in.Lock.Images["receptor"], in.Platform, in.Mirrors), Comment: in.Lock.Images["receptor"].Ref})
	}
	for i, cf := range def.CopyFrom {
		add(stage{Name: fmt.Sprintf("copy%d", i), From: imageRef(in.Lock.Images["copy_from:"+cf.Dest], in.Platform, in.Mirrors), Comment: cf.Image})
	}
	add(stage{Name: "os", From: imageRef(in.Lock.Base, in.Platform, in.Mirrors), Comment: in.Lock.Base.Ref, Instrs: b.osStage()})
	if len(b.pyLock.Sdists) > 0 {
		add(stage{Name: "wheels", From: "os", Comment: "wheels: Python packages that have no wheel for this platform are compiled here", Instrs: b.wheelsStage()})
	}
	add(stage{Name: "final", From: "os", Instrs: b.finalStage()})

	var buf strings.Builder
	fmt.Fprintf(&buf, "# Generated by shale. Do not edit.\n# variant %s, platform %s\n", in.Variant.Name, in.Platform)
	for _, s := range stages {
		buf.WriteString("\n")
		if s.Comment != "" {
			buf.WriteString("# " + s.Comment + "\n")
		}
		fmt.Fprintf(&buf, "FROM %s AS %s\n", s.From, s.Name)
		for _, instr := range s.Instrs {
			buf.WriteString(instr + "\n")
		}
	}
	return []byte(buf.String()), nil
}

// rpmRun is one RUN of package commands. It starts with ": refresh=<date>",
// a shell no-op whose text changes when shale update records a new refresh date,
// so the engine's layer cache cannot serve packages from before the update.
func (b *builder) rpmRun(cmds ...string) string {
	all := []string{": refresh=" + b.refresh}
	all = append(all, cmds...)
	all = append(all, b.pm+" clean all", "rm -rf /var/lib/dnf/history.* /var/log/dnf.* /var/log/hawkey.log")
	return run(nil, all...)
}

func (b *builder) install(repo string, pkgs []string) string {
	cmd := b.pm + " install -y" + b.pmOpts
	if repo != "" {
		cmd += " --enablerepo " + repo
	}
	return cmd + " " + strings.Join(pkgs, " ")
}

func (b *builder) steps(at string) []string {
	var out []string
	for _, s := range b.def.Steps {
		if s.At != at {
			continue
		}
		if len(s.Raw) > 0 {
			out = append(out, s.Raw...)
		}
		var cmds []string
		for _, c := range s.Run {
			if c = strings.TrimSpace(c); c != "" {
				cmds = append(cmds, c)
			}
		}
		if len(cmds) > 0 {
			out = append(out, fmt.Sprintf("RUN set -e; export PYCMD=%s PKGMGR=%s; cd /; %s",
				b.py, b.pm, strings.Join(cmds, "; ")))
		}
	}
	return out
}

func (b *builder) osStage() []string {
	out := []string{"USER root"}
	if *b.def.Base.Update {
		out = append(out, b.rpmRun(b.pm+" update -y"))
	}
	out = append(out, b.steps("base")...)

	names := make([]string, 0, len(b.def.System.Repos))
	for n := range b.def.System.Repos {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r := b.def.System.Repos[n]
		disable := r.Enabled != nil && !*r.Enabled
		sed := "sed -i 's/^enabled=1/enabled=0/' /etc/yum.repos.d/" + n + "*.repo"
		switch {
		case r.File != "":
			out = append(out, fmt.Sprintf("COPY --chmod=644 repos/%s.repo /etc/yum.repos.d/%s.repo", n, n))
			if disable {
				out = append(out, run(nil, sed))
			}
		case r.Package != "":
			cmds := []string{b.install("", []string{r.Package})}
			if disable {
				cmds = append(cmds, sed)
			}
			out = append(out, b.rpmRun(cmds...))
		}
	}

	ip := b.def.Python.Interpreter
	var cmds []string
	if ip.Package != "" {
		cmds = append(cmds, b.install("", []string{ip.Package}))
	}
	var alt []string
	if *ip.SetDefault {
		alt = []string{
			"alternatives --install /usr/bin/python3 python3 " + b.py + " 1",
			"alternatives --install /usr/bin/python python " + b.py + " 1",
		}
	}
	switch {
	case ip.Package != "":
		out = append(out, b.rpmRun(append(cmds, alt...)...))
	case len(alt) > 0:
		out = append(out, run(nil, alt...))
	}
	return out
}

func (b *builder) wheelsStage() []string {
	var out []string
	keys := make([]string, 0, len(b.def.Python.BuildEnv))
	for k := range b.def.Python.BuildEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, "ENV "+k+"="+dq(b.def.Python.BuildEnv[k]))
	}
	if len(b.in.Lock.System.Compile) > 0 {
		var pkgs []string
		for _, p := range b.in.Lock.System.Compile {
			pkgs = append(pkgs, p.Name)
		}
		out = append(out, b.rpmRun(b.install("", pkgs)))
	}
	out = append(out, b.steps("compile")...)
	// The sdists' locked build requirements go into this throwaway stage,
	// then each sdist is built against them, with nothing from the network.
	var cmds []string
	if len(b.pyLock.Build) > 0 {
		cmds = append(cmds, b.pip+" install"+pipOffline+" --break-system-packages --require-hashes --find-links /tmp/python -r /tmp/python/build.txt")
	}
	cmds = append(cmds, b.pip+" wheel"+pipOffline+" --no-build-isolation --require-hashes --find-links /tmp/python -r /tmp/python/sdists.txt -w /wheels")
	out = append(out, run([]string{"--mount=type=bind,source=python,target=/tmp/python"}, cmds...))
	return out
}

func (b *builder) finalStage() []string {
	def := b.def
	var out []string

	// Runtime rpms and the baseline: one RUN, with a separate install per
	// repository a package is pinned to.
	{
		repoOf := map[string]string{}
		for _, p := range def.System.Runtime {
			repoOf[p.Name] = p.Repo
		}
		group := map[string][]string{}
		for _, p := range b.in.Lock.System.Runtime {
			group[repoOf[p.Name]] = append(group[repoOf[p.Name]], p.Name)
		}
		for _, p := range Baseline {
			if !slices.ContainsFunc(b.in.Lock.System.Runtime, func(l lock.PackageSource) bool { return l.Name == p }) {
				group[""] = append(group[""], p)
			}
		}
		repos := make([]string, 0, len(group))
		for r := range group {
			repos = append(repos, r)
		}
		sort.Strings(repos)
		var cmds []string
		for _, r := range repos {
			cmds = append(cmds, b.install(r, group[r]))
		}
		out = append(out, b.rpmRun(cmds...))
	}
	if cp := def.System.CryptoPolicy; cp != "" {
		out = append(out, run(nil, "update-crypto-policies --set "+cp))
	}

	// Entrypoint, receptor, copy_from, user, workdir, files.
	out = append(out, "COPY --chmod=755 entrypoint /opt/builder/bin/entrypoint")
	if def.Receptor.Version != "" {
		out = append(out, "COPY --from=receptor /usr/bin/receptor /usr/bin/receptor")
	}
	for i, cf := range def.CopyFrom {
		out = append(out, fmt.Sprintf("COPY --from=copy%d %s %s", i, cf.Src, cf.Dest))
	}
	out = append(out, b.userBlock())
	for i, f := range def.Files {
		if f.Link != "" {
			out = append(out, run(nil, "mkdir -p "+path.Dir(f.Dest), "ln -sf "+f.Link+" "+f.Dest))
			continue
		}
		out = append(out, fmt.Sprintf("COPY --chmod=%s files/%d %s", f.Mode, i, f.Dest))
	}
	out = append(out, b.steps("system")...)

	// Python.
	out = append(out, b.pythonBlock()...)
	out = append(out, b.steps("python")...)

	// Collections.
	for _, c := range b.in.Lock.Collections {
		ns, name, _ := strings.Cut(c.Name, ".")
		out = append(out, fmt.Sprintf("COPY collections/%s /usr/share/ansible/collections/ansible_collections/%s/%s", c.Name, ns, name))
	}
	out = append(out, b.steps("collections")...)
	out = append(out, b.permissions())

	// Metadata.
	keys := sortedKeys(def.Env)
	for _, k := range keys {
		out = append(out, "ENV "+k+"="+dq(def.Env[k]))
	}
	out = append(out, "LABEL ansible-execution-environment=true")
	for _, k := range sortedKeys(def.Labels) {
		out = append(out, "LABEL "+k+"="+dq(def.Labels[k]))
	}
	out = append(out, fmt.Sprintf("USER %d", *def.User.UID), "WORKDIR "+b.workdir)
	out = append(out, "ENTRYPOINT "+jsonList("/opt/builder/bin/entrypoint", "dumb-init"), `CMD ["bash"]`)
	return out
}

// jsonList is a Containerfile exec-form list.
func jsonList(items ...string) string {
	b, _ := json.Marshal(items)
	return string(b)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// homeDirs are the workdir and, when it differs, the user's home.
func (b *builder) homeDirs() []string {
	u := b.def.User
	dirs := []string{b.workdir}
	if u.Name != "" && u.Home != b.workdir {
		dirs = append(dirs, u.Home)
	}
	return dirs
}

// userBlock creates the workdir and, with user.name, the account, whose
// primary group is 0 as controllers expect.
func (b *builder) userBlock() string {
	u := b.def.User
	cmds := []string{"mkdir -p " + strings.Join(b.homeDirs(), " ")}
	if b.def.Receptor.Version != "" {
		cmds = append(cmds, "mkdir -p /etc/receptor")
	}
	if u.Name != "" {
		cmds = append(cmds, fmt.Sprintf("useradd -M -u %d -g 0 -d %s %s", *u.UID, u.Home, u.Name))
	}
	if *b.def.Options.RelaxPasswdPermissions {
		cmds = append(cmds, "chmod ug+rw /etc/passwd")
	}
	return run(nil, cmds...)
}

// permissions runs after every step: the workdir and home belong to group 0,
// which can write everything in them, so a job running as any uid in group
// 0 (OpenShift, a container group) can use them.
func (b *builder) permissions() string {
	dirs := strings.Join(b.homeDirs(), " ")
	var cmds []string
	if u := b.def.User; u.Name != "" {
		cmds = append(cmds, fmt.Sprintf("chown -R %s:0 %s", u.Name, u.Home))
	}
	return run(nil, append(cmds, "chgrp -R 0 "+dirs, "chmod -R ug+rwx "+dirs)...)
}

func (b *builder) pythonBlock() []string {
	pl := b.pyLock
	mounts := []string{"--mount=type=bind,source=python,target=/tmp/python"}
	install := b.pip + " install" + pipOffline + " --break-system-packages"
	cmds := []string{install + " --require-hashes --find-links /tmp/python -r /tmp/python/wheels.txt"}
	if len(pl.Sdists) > 0 {
		mounts = append(mounts, "--mount=type=bind,from=wheels,source=/wheels,target=/tmp/wheels")
		var reqs []string
		for _, p := range pl.Sdists {
			reqs = append(reqs, p.Name+"=="+p.Version)
		}
		// Built in the wheels stage from sdists whose hashes were checked.
		cmds = append(cmds, install+" --find-links /tmp/wheels "+strings.Join(reqs, " "))
	}
	if *b.def.Python.Interpreter.SetDefault {
		cmds = append(cmds, `alternatives --install /usr/bin/pip3 pip3 "$(command -v pip`+pl.PythonVersion+`)" 1`)
	}
	return []string{run(mounts, cmds...)}
}

// requirements renders pins as a pip requirements file with hashes.
func requirements(pins []lock.PythonPin) string {
	var b strings.Builder
	for _, p := range pins {
		b.WriteString(p.Name + "==" + p.Version)
		for _, h := range p.Hashes {
			b.WriteString(" \\\n    --hash=" + h)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// WriteContext writes the build context for in into outDir.
func WriteContext(in Input, outDir string) error {
	cf, err := render(in)
	if err != nil {
		return err
	}
	// Clear only what a rendering writes, so a stray outDir is never wiped.
	for _, n := range []string{"Containerfile", "entrypoint", "files", "repos", "python", "collections"} {
		if err := os.RemoveAll(filepath.Join(outDir, n)); err != nil {
			return err
		}
	}
	w := func(rel string, data []byte, mode os.FileMode) error {
		p := filepath.Join(outDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, data, mode)
	}
	if err := w("Containerfile", cf, 0o644); err != nil {
		return err
	}
	if err := w("entrypoint", entrypoint, 0o755); err != nil {
		return err
	}
	def := in.Variant.Def

	for i, f := range def.Files {
		switch {
		case f.Content != "":
			if err := w(fmt.Sprintf("files/%d", i), []byte(f.Content), 0o644); err != nil {
				return err
			}
		case f.Src != "":
			data, err := os.ReadFile(filepath.Join(in.ProjectDir, filepath.FromSlash(f.Src)))
			if err != nil {
				return fmt.Errorf("files[%d]: %w", i, err)
			}
			if err := w(fmt.Sprintf("files/%d", i), data, 0o644); err != nil {
				return err
			}
		}
	}
	for n, r := range def.System.Repos {
		if r.File == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(in.ProjectDir, filepath.FromSlash(r.File)))
		if err != nil {
			return fmt.Errorf("system.repos.%s: %w", n, err)
		}
		if err := w("repos/"+n+".repo", data, 0o644); err != nil {
			return err
		}
	}

	pl := in.Lock.Python[in.Platform]
	if err := w("python/wheels.txt", []byte(requirements(pl.Wheels)), 0o644); err != nil {
		return err
	}
	if len(pl.Sdists) > 0 {
		if err := w("python/sdists.txt", []byte(requirements(pl.Sdists)), 0o644); err != nil {
			return err
		}
	}
	if len(pl.Build) > 0 {
		if err := w("python/build.txt", []byte(requirements(pl.Build)), 0o644); err != nil {
			return err
		}
	}

	for _, c := range in.Lock.Collections {
		src := CollectionCachePath(in.CacheDir, c.Name, c.Version)
		if err := extractCollection(src, c, def.Galaxy.Strip, filepath.Join(outDir, "collections", c.Name)); err != nil {
			return err
		}
	}
	return nil
}
