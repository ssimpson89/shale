// Package ansiblebuilder converts ansible-builder (schema v3) definitions into an
// shale.yml. Anything it cannot map faithfully becomes a warning, so the output
// can be reviewed before it is trusted.
package ansiblebuilder

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ssimpson89/shale/internal/bindep"
	"github.com/ssimpson89/shale/internal/pep440"
	"go.yaml.in/yaml/v4"
)

// Report lists what the import could not carry over exactly, one line per
// kind of problem. Every entry is something to finish by hand.
type Report struct {
	Warnings []string
	kinds    []string
	items    map[string][]string
}

// add records item (may be empty) under the kind of problem it is.
func (r *Report) add(kind, item string) {
	if r.items == nil {
		r.items = map[string][]string{}
	}
	if _, ok := r.items[kind]; !ok {
		r.kinds = append(r.kinds, kind)
		r.items[kind] = nil
	}
	if item != "" && !slices.Contains(r.items[kind], item) {
		r.items[kind] = append(r.items[kind], item)
	}
}

// finish turns what add recorded into Warnings.
func (r *Report) finish() {
	for _, k := range r.kinds {
		w := "do by hand: " + k
		if items := r.items[k]; len(items) > 0 {
			w += ": " + strings.Join(items, ", ")
		}
		r.Warnings = append(r.Warnings, w)
	}
}

// The kinds of problem the report groups by.
const (
	notImported     = "not imported"
	reviewSteps     = "steps copied verbatim, review them"
	buildDirSteps   = "steps that use _build/, which shale's build context does not have; make each a files entry"
	pipSteps        = "steps that run pip install: list the packages under python.packages instead (shale installs pip only with them, so a step at base or compile has no pip)"
	pythonSkipped   = "Python requirements not imported (option, URL, marker or extra)"
	systemSkipped   = "system packages not imported (not rpm, or a profile other than compile)"
	systemVersions  = "system package versions not imported"
	coreByHand      = "set ansible_core, which shale requires"
	buildFilesKind  = "additional_build_files not imported; list what the image needs under files"
	packageManager  = "package manager not supported (shale needs dnf or microdnf)"
	baseImageMissed = "images.base_image.name missing; set base.image"
)

// ---- output tree ----

// The output is built as yaml.Node trees, in the key order of the reference
// file: base, ansible_core, ansible_runner, python, collections, system,
// options, steps.

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func put(m *yaml.Node, key string, v *yaml.Node) {
	m.Content = append(m.Content, scalar(key), v)
}

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// quoted is a string written in double quotes, as version ranges are.
func quoted(s string) *yaml.Node {
	n := scalar(s)
	n.Style = yaml.DoubleQuotedStyle
	return n
}

func null() *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"} }

func boolean(b bool) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(b)}
}

func list(items ...string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, s := range items {
		n.Content = append(n.Content, scalar(s))
	}
	return n
}

// step is one raw build step.
type step struct{ id, at, line string }

func (s step) node() *yaml.Node {
	m := mapping()
	put(m, "id", scalar(s.id))
	put(m, "at", scalar(s.at))
	put(m, "raw", list(s.line))
	return m
}

func stepList(steps []step) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, s := range steps {
		n.Content = append(n.Content, s.node())
	}
	return n
}

// ---- ansible-builder input ----

type abFile struct {
	Version int `yaml:"version"`
	Images  struct {
		BaseImage struct {
			Name string `yaml:"name"`
		} `yaml:"base_image"`
	} `yaml:"images"`
	Options      map[string]any `yaml:"options"`
	Dependencies struct {
		Galaxy            any `yaml:"galaxy"`
		Python            any `yaml:"python"`
		System            any `yaml:"system"`
		PythonInterpreter struct {
			PackageSystem string `yaml:"package_system"`
			PythonPath    string `yaml:"python_path"`
		} `yaml:"python_interpreter"`
		AnsibleCore struct {
			PackagePip string `yaml:"package_pip"`
		} `yaml:"ansible_core"`
		AnsibleRunner struct {
			PackagePip string `yaml:"package_pip"`
		} `yaml:"ansible_runner"`
		Exclude map[string]any `yaml:"exclude"`
	} `yaml:"dependencies"`
	AdditionalBuildFiles []struct {
		Src  string `yaml:"src"`
		Dest string `yaml:"dest"`
	} `yaml:"additional_build_files"`
	AdditionalBuildSteps map[string]any `yaml:"additional_build_steps"`
}

var knownTop = map[string]bool{"version": true, "images": true, "options": true, "dependencies": true,
	"additional_build_files": true, "additional_build_steps": true}

type variant struct {
	file, name string
	core       pep440.Version // the first version in ansible_core's range
	def        *yaml.Node
	steps      []step
}

// stageOrder is the order ansible-builder runs the build step groups in,
// each with the shale stage that runs at the same point: prepend_final before
// anything else is installed, append_final after the Python packages and
// collections.
var stageOrder = []struct{ key, at string }{
	{"prepend_base", "base"}, {"append_base", "base"},
	{"prepend_builder", "compile"}, {"append_builder", "compile"},
	{"prepend_final", "base"}, {"append_final", "collections"},
}

var (
	pkgmgrRE = regexp.MustCompile(`\$(?:\{PKGMGR\}|PKGMGR\b)`)
	pycmdRE  = regexp.MustCompile(`\$(?:\{PYCMD\}|PYCMD\b)`)
	pyReqRE  = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(.*)$`)
	pyCmtRE  = regexp.MustCompile(`(^|\s)#.*$`)
	// pipInstallRE matches pip install, pip3 install and -m pip install.
	pipInstallRE = regexp.MustCompile(`\bpip[0-9.]*\s+install\b`)
)

// Convert reads every execution-environment*.yml in dir and returns the shale.yml
// text and what needs review.
func Convert(dir string) ([]byte, *Report, error) {
	var files []string
	for _, pat := range []string{"execution-environment*.yml", "execution-environment*.yaml"} {
		m, err := filepath.Glob(filepath.Join(dir, pat))
		if err != nil {
			return nil, nil, err
		}
		files = append(files, m...)
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no execution-environment*.yml in %s", dir)
	}
	rep := &Report{}
	var vs []*variant
	for _, f := range files {
		v, err := convert(dir, f, rep)
		if err != nil {
			return nil, nil, err
		}
		vs = append(vs, v)
	}
	vs = nameVariants(vs)

	root := mapping()
	put(root, "schema", scalar("shale/v1"))
	put(root, "image", scalar("ghcr.io/example/my-ee"))
	rep.add("image is a placeholder (ghcr.io/example/my-ee); set it before publishing", "")
	for _, v := range vs {
		if len(v.steps) > 0 {
			put(v.def, "steps", stepList(v.steps))
		}
		for _, st := range v.steps {
			rep.add(reviewSteps, st.id)
		}
	}
	if len(vs) == 1 {
		root.Content = append(root.Content, vs[0].def.Content...)
	} else {
		defs := make([]*yaml.Node, len(vs))
		for i, v := range vs {
			defs[i] = v.def
		}
		root.Content = append(root.Content, hoist(defs).Content...)
		vmap := mapping()
		for _, v := range vs {
			put(vmap, v.name, v.def)
		}
		put(root, "variants", vmap)
	}
	rep.finish()

	out, err := render(root)
	if err != nil {
		return nil, nil, err
	}
	var b bytes.Buffer
	b.WriteString("# Imported from ansible-builder by shale init --from ansible-builder. Review the\n# warnings at the end of this file, then run shale check and shale build.\n")
	b.Write(out)
	if len(rep.Warnings) > 0 {
		b.WriteString("\n# Import warnings:\n")
		for _, w := range rep.Warnings {
			b.WriteString("# - " + strings.Join(strings.Fields(w), " ") + "\n")
		}
	}
	return b.Bytes(), rep, nil
}

// hoist moves what every one of defs has in common into the mapping it
// returns, removing it from each: equal values whole, mappings key by key,
// and the items every list of plain values shares. Lists of mappings (steps,
// files) move only when they are equal whole, so their order is kept.
func hoist(defs []*yaml.Node) *yaml.Node {
	shared := mapping()
	var keys []string
	for i := 0; i+1 < len(defs[0].Content); i += 2 {
		keys = append(keys, defs[0].Content[i].Value)
	}
	for _, key := range keys {
		vals := make([]*yaml.Node, len(defs))
		for j, d := range defs {
			if vals[j] = value(d, key); vals[j] == nil {
				break
			}
		}
		if slices.Contains(vals, nil) {
			continue
		}
		switch {
		case allEqual(vals):
			put(shared, key, vals[0])
			for _, d := range defs {
				remove(d, key)
			}
		case allKind(vals, yaml.MappingNode):
			if sub := hoist(vals); len(sub.Content) > 0 {
				put(shared, key, sub)
			}
		case allKind(vals, yaml.SequenceNode) && plainItems(vals):
			var common []string
			for _, it := range vals[0].Content {
				if slices.IndexFunc(vals, func(v *yaml.Node) bool { return !hasScalar(v, it.Value) }) < 0 {
					common = append(common, it.Value)
				}
			}
			if len(common) > 0 {
				put(shared, key, list(common...))
				for _, v := range vals {
					v.Content = slices.DeleteFunc(v.Content, func(n *yaml.Node) bool { return slices.Contains(common, n.Value) })
				}
			}
		}
	}
	// A value hoisting emptied is removed, so the variant does not say {}.
	for _, d := range defs {
		for i := 0; i+1 < len(d.Content); {
			if v := d.Content[i+1]; (v.Kind == yaml.MappingNode || v.Kind == yaml.SequenceNode) && len(v.Content) == 0 {
				d.Content = slices.Delete(d.Content, i, i+2)
				continue
			}
			i += 2
		}
	}
	return shared
}

func value(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func remove(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = slices.Delete(m.Content, i, i+2)
			return
		}
	}
}

func allEqual(ns []*yaml.Node) bool {
	want, _ := yaml.Dump(ns[0])
	for _, n := range ns[1:] {
		if got, _ := yaml.Dump(n); string(got) != string(want) {
			return false
		}
	}
	return true
}

func allKind(ns []*yaml.Node, k yaml.Kind) bool {
	return !slices.ContainsFunc(ns, func(n *yaml.Node) bool { return n.Kind != k })
}

func plainItems(seqs []*yaml.Node) bool {
	for _, s := range seqs {
		if slices.ContainsFunc(s.Content, func(n *yaml.Node) bool { return n.Kind != yaml.ScalarNode }) {
			return false
		}
	}
	return true
}

func hasScalar(seq *yaml.Node, v string) bool {
	return slices.ContainsFunc(seq.Content, func(n *yaml.Node) bool { return n.Value == v })
}

// nameVariants makes the file with the newest ansible-core the default
// variant and names the others from their file suffix.
func nameVariants(vs []*variant) []*variant {
	if len(vs) == 1 {
		vs[0].name = "default"
		return vs
	}
	def := 0
	for i, v := range vs {
		if v.core.Compare(vs[def].core) > 0 {
			def = i
		}
	}
	taken := map[string]bool{"default": true}
	for i, v := range vs {
		if i == def {
			v.name = "default"
			continue
		}
		base := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(v.file), ".yml"), ".yaml")
		suffix := strings.TrimLeft(strings.TrimPrefix(base, "execution-environment"), "-_.")
		v.name = strings.Trim(badName.ReplaceAllString(strings.ToLower(suffix), "-"), "-._")
		if v.name == "" || taken[v.name] {
			v.name = "legacy"
		}
		if taken[v.name] {
			v.name = "variant" + strconv.Itoa(i+1)
		}
		taken[v.name] = true
	}
	out := []*variant{vs[def]}
	for i, v := range vs {
		if i != def {
			out = append(out, v)
		}
	}
	return out
}

var (
	badName   = regexp.MustCompile(`[^a-z0-9]+`)
	versionRE = regexp.MustCompile(`[0-9]+(\.[0-9]+)*`)
)

// ---- converting one file ----

func convert(dir, path string, rep *Report) (*variant, error) {
	name := filepath.Base(path)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ab abFile
	if err := yaml.Unmarshal(data, &ab); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var top map[string]any
	_ = yaml.Unmarshal(data, &top)
	if ab.Version != 3 {
		return nil, fmt.Errorf("%s: unsupported ansible-builder schema version %d (shale imports version 3)", name, ab.Version)
	}
	var unknown []string
	for k := range top {
		if !knownTop[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		rep.add(notImported, k)
	}

	v := &variant{file: name, def: mapping()}
	d := v.def

	// base
	base := mapping()
	if ab.Images.BaseImage.Name == "" {
		rep.add(baseImageMissed, name)
	}
	put(base, "image", scalar(ab.Images.BaseImage.Name))
	pkgmgr := "dnf"
	if p, _ := ab.Options["package_manager_path"].(string); p != "" {
		pkgmgr = filepath.Base(p)
		if pkgmgr != "dnf" && pkgmgr != "microdnf" {
			rep.add(packageManager, pkgmgr)
		}
	}
	put(d, "base", base)

	// ansible-core and runner
	core, ok := pipRange(ab.Dependencies.AnsibleCore.PackagePip, "ansible-core")
	if !ok {
		rep.add(coreByHand, name+" ("+ab.Dependencies.AnsibleCore.PackagePip+")")
	} else if core == "" {
		rep.add(coreByHand, name+" (no version range)")
	} else {
		put(d, "ansible_core", quoted(core))
		v.core, _ = pep440.Parse(versionRE.FindString(core))
	}
	if r, ok := pipRange(ab.Dependencies.AnsibleRunner.PackagePip, "ansible-runner"); !ok {
		rep.add(notImported, "dependencies.ansible_runner.package_pip "+ab.Dependencies.AnsibleRunner.PackagePip)
	} else if r != "" {
		put(d, "ansible_runner", quoted(r))
	}

	// python
	py := mapping()
	pyPath := "/usr/bin/python3"
	if ip := ab.Dependencies.PythonInterpreter; ip.PackageSystem != "" || ip.PythonPath != "" {
		in := mapping()
		if ip.PackageSystem != "" {
			put(in, "package", scalar(ip.PackageSystem))
		}
		if ip.PythonPath != "" {
			put(in, "path", scalar(ip.PythonPath))
			pyPath = ip.PythonPath
		}
		put(py, "interpreter", in)
	}
	if lines, err := lineSource(dir, ab.Dependencies.Python, "dependencies.python"); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	} else if len(lines) > 0 {
		if pk := pythonPackages(lines, rep); len(pk.Content) > 0 {
			put(py, "packages", pk)
		}
	}
	if ex := stringList(ab.Dependencies.Exclude["python"]); len(ex) > 0 {
		put(py, "exclude", list(ex...))
	}
	if len(py.Content) > 0 {
		put(d, "python", py)
	}

	// collections
	if g := ab.Dependencies.Galaxy; g != nil {
		cols, err := galaxyCollections(dir, g, rep)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(cols.Content) > 0 {
			put(d, "collections", cols)
		}
	}

	// system
	sys := mapping()
	if lines, err := lineSource(dir, ab.Dependencies.System, "dependencies.system"); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	} else if len(lines) > 0 {
		entries, err := bindep.Parse(strings.Join(lines, "\n"), name)
		if err != nil {
			return nil, fmt.Errorf("%s: dependencies.system: %w", name, err)
		}
		runtime, compile := splitBindep(entries, rep)
		if len(runtime) > 0 {
			put(sys, "runtime", list(runtime...))
		}
		if len(compile) > 0 {
			put(sys, "compile", list(compile...))
		}
	}
	if ex := stringList(ab.Dependencies.Exclude["system"]); len(ex) > 0 {
		put(sys, "exclude", list(ex...))
	}
	if len(sys.Content) > 0 {
		put(d, "system", sys)
	}
	if _, ok := ab.Dependencies.Exclude["all_from_collections"]; ok {
		rep.add(notImported, "dependencies.exclude.all_from_collections")
	}

	// options
	opts := mapping()
	for _, k := range sortedKeys(ab.Options) {
		switch k {
		case "package_manager_path":
		case "relax_passwd_permissions":
			if b, ok := ab.Options[k].(bool); ok {
				put(opts, "relax_passwd_permissions", boolean(b))
			}
		case "workdir":
			if s, ok := ab.Options[k].(string); ok {
				put(opts, "workdir", scalar(s))
			}
		default:
			rep.add(notImported, "options."+k)
		}
	}
	if len(opts.Content) > 0 {
		put(d, "options", opts)
	}

	// build files and steps
	v.steps = buildSteps(&ab, pkgmgr, pyPath, rep)
	return v, nil
}

// pipRange strips the package name from a pip requirement. ok is false when
// the text is not "<name><range>".
func pipRange(req, name string) (string, bool) {
	req = strings.TrimSpace(req)
	if req == "" {
		return "", true
	}
	if !strings.HasPrefix(req, name) {
		return "", false
	}
	rest := strings.ReplaceAll(strings.TrimSpace(strings.TrimPrefix(req, name)), " ", "")
	if rest != "" && !strings.ContainsAny(rest[:1], "<>=!~") {
		return "", false
	}
	return rest, true
}

// lineSource returns the lines of a dependencies entry that is a file path or
// an inline list.
func lineSource(dir string, v any, what string) ([]string, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		b, err := os.ReadFile(filepath.Join(dir, t))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return strings.Split(string(b), "\n"), nil
	case []any:
		return stringList(t), nil
	}
	return nil, fmt.Errorf("%s must be a file name or a list", what)
}

func stringList(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func pythonPackages(lines []string, rep *Report) *yaml.Node {
	pk := mapping()
	for _, raw := range lines {
		line := strings.TrimSpace(pyCmtRE.ReplaceAllString(raw, ""))
		if line == "" {
			continue
		}
		m := pyReqRE.FindStringSubmatch(line)
		if m == nil {
			rep.add(pythonSkipped, line)
			continue
		}
		rest := strings.TrimSpace(m[2])
		switch {
		case rest == "":
			put(pk, m[1], null())
		case strings.ContainsAny(rest, ";@[") || !strings.ContainsAny(rest[:1], "<>=!~"):
			rep.add(pythonSkipped, line)
		default:
			put(pk, m[1], quoted(strings.ReplaceAll(rest, " ", "")))
		}
	}
	return pk
}

func galaxyCollections(dir string, g any, rep *Report) (*yaml.Node, error) {
	var doc map[string]any
	switch t := g.(type) {
	case string:
		b, err := os.ReadFile(filepath.Join(dir, t))
		if err != nil {
			return nil, fmt.Errorf("dependencies.galaxy: %w", err)
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", t, err)
		}
	case map[string]any:
		doc = t
	default:
		return nil, fmt.Errorf("dependencies.galaxy must be a file name or a mapping")
	}
	if _, ok := doc["roles"]; ok {
		rep.add(notImported, "galaxy roles")
	}
	out := mapping()
	collections, _ := doc["collections"].([]any)
	for _, it := range collections {
		var name, version, source string
		switch t := it.(type) {
		case string:
			name = t
		case map[string]any:
			name, _ = t["name"].(string)
			version, _ = t["version"].(string)
			source, _ = t["source"].(string)
			if ty, _ := t["type"].(string); ty != "" && ty != "galaxy" {
				rep.add(notImported, "collection "+name+" of type "+ty)
				continue
			}
		}
		if i := strings.IndexAny(name, "<>=!"); i > 0 { // "ns.name>=1" in the short form
			version, name = name[i:], name[:i]
		}
		if name == "" {
			continue
		}
		if version == "*" {
			version = ""
		}
		ver := null()
		if version != "" {
			ver = quoted(version)
		}
		if source != "" {
			c := mapping()
			put(c, "version", ver)
			put(c, "source", scalar(source))
			ver = c
		}
		put(out, name, ver)
	}
	return out, nil
}

// splitBindep sorts bindep entries into runtime and compile package lists.
func splitBindep(entries []bindep.Entry, rep *Report) (runtime, compile []string) {
	seen := map[string]bool{}
	for _, e := range entries {
		var platforms, profiles []string
		for _, c := range e.Conds {
			for _, t := range c.Terms {
				if !t.Positive {
					continue
				}
				if strings.HasPrefix(t.Profile, "platform:") {
					platforms = append(platforms, strings.TrimPrefix(t.Profile, "platform:"))
				} else {
					profiles = append(profiles, t.Profile)
				}
			}
		}
		if len(platforms) > 0 && !anyRPM(platforms) {
			rep.add(systemSkipped, e.Name)
			continue
		}
		key := e.Name
		switch {
		case len(profiles) == 0:
			if !seen["r:"+key] {
				seen["r:"+key] = true
				runtime = append(runtime, e.Name)
			}
		case len(profiles) == 1 && profiles[0] == "compile":
			if !seen["c:"+key] {
				seen["c:"+key] = true
				compile = append(compile, e.Name)
			}
		default:
			rep.add(systemSkipped, e.Name)
		}
		if e.Version != "" {
			rep.add(systemVersions, e.Name+" "+e.Version)
		}
	}
	return
}

func anyRPM(platforms []string) bool {
	for _, p := range platforms {
		switch p {
		case "rpm", "redhat", "centos", "rhel", "fedora", "rocky", "almalinux", "ol", "amzn", "suse", "opensuse":
			return true
		}
	}
	return false
}

// buildSteps maps additional_build_steps. Every line becomes a raw step,
// with $PKGMGR and $PYCMD replaced; a line that uses _build/ gets a warning,
// because shale's build context has no _build.
func buildSteps(ab *abFile, pkgmgr, pyPath string, rep *Report) []step {
	var steps []step
	for _, st := range stageOrder {
		var lines []string
		switch t := ab.AdditionalBuildSteps[st.key].(type) {
		case string:
			for _, l := range strings.Split(t, "\n") {
				if strings.TrimSpace(l) != "" {
					lines = append(lines, l)
				}
			}
		case []any:
			lines = stringList(t)
		}
		for n, line := range lines {
			line = pycmdRE.ReplaceAllLiteralString(pkgmgrRE.ReplaceAllLiteralString(line, pkgmgr), pyPath)
			id := fmt.Sprintf("%s-%d", strings.ReplaceAll(st.key, "_", "-"), n+1)
			if strings.Contains(line, "_build/") {
				rep.add(buildDirSteps, id)
			}
			if pipInstallRE.MatchString(line) {
				rep.add(pipSteps, id)
			}
			steps = append(steps, step{id, st.at, line})
		}
	}
	for _, k := range sortedKeys(ab.AdditionalBuildSteps) {
		if !slices.ContainsFunc(stageOrder, func(st struct{ key, at string }) bool { return st.key == k }) {
			rep.add(notImported, "additional_build_steps."+k)
		}
	}
	if len(ab.AdditionalBuildFiles) > 0 {
		rep.add(buildFilesKind, "")
	}
	return steps
}

// render encodes the tree as YAML with a blank line before each top-level key.
func render(root *yaml.Node) ([]byte, error) {
	b, err := yaml.Dump(root, yaml.WithIndent(2), yaml.WithLineWidth(-1))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	var out []string
	for i, l := range lines {
		if i > 1 && len(l) > 0 && l[0] != ' ' && l[0] != '-' {
			out = append(out, "")
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}
