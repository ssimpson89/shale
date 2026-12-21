package spec

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/ssimpson89/shale/internal/bindep"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/pep440"
)

// NormalizeConstraint maps shale.yml's "==" to Masterminds' "=" and treats an
// empty string as any version. shale check and the resolver share it.
func NormalizeConstraint(c string) string {
	c = strings.TrimSpace(strings.ReplaceAll(c, "==", "="))
	if c == "" {
		return "*"
	}
	return c
}

// UnsafeProjectPath reports whether rel is absolute or climbs out of the
// project directory, which files[].src and system.repos.*.file must not.
func UnsafeProjectPath(rel string) bool {
	clean := filepath.Clean(filepath.FromSlash(rel))
	return filepath.IsAbs(clean) || strings.HasPrefix(rel, "/") || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

// CheckRunCommand refuses a step run command that would break the single RUN
// line the commands are joined into: several lines, a comment, a trailing
// backslash or a trailing &. c is the command with surrounding space trimmed.
func CheckRunCommand(c string) error {
	if strings.Contains(c, "\n") {
		return errors.New("a command spans several lines; write one command per list item")
	}
	if strings.HasPrefix(c, "#") || strings.Contains(c, " #") || strings.HasSuffix(c, `\`) || strings.HasSuffix(c, "&") {
		return fmt.Errorf("command %q has a comment, a trailing backslash or a trailing &; write one plain command per list item", c)
	}
	return nil
}

// galaxyClause is one clause of a collection range, as ansible-galaxy reads
// them: an optional operator and a version of up to three numbers.
var galaxyClause = regexp.MustCompile(`^(==|!=|>=|<=|>|<)?\s*([0-9]+(\.[0-9]+){0,2}(-[0-9A-Za-z.-]+)?)$`)

// checkBare is the one rule for a version written without an operator, in
// ansible_core, ansible_runner and collections: a full version (2.20.12)
// means exactly that one, and a partial one (2.20) is refused, since
// ansible-galaxy and pip read it as exact while people mean the series.
func checkBare(v string) error {
	v = strings.TrimSpace(v)
	if v == "" || v[0] < '0' || v[0] > '9' {
		return nil
	}
	parts := strings.Split(v, ".")
	last, err := strconv.Atoi(parts[len(parts)-1])
	if len(parts) >= 3 || err != nil {
		return nil
	}
	next := strings.Join(append(slices.Clone(parts[:len(parts)-1]), strconv.Itoa(last+1)), ".")
	return fmt.Errorf("%q is a partial version: write \">=%s,<%s\" for any %s.x, or a full version such as \"%s\" for exactly that one",
		v, v, next, v, v+strings.Repeat(".0", 3-len(parts)))
}

// CheckCollectionRange checks a collection's version range: "" or "*" for
// any, else comma-separated clauses that some version can satisfy.
func CheckCollectionRange(r string) error {
	r = strings.TrimSpace(r)
	if r == "" || r == "*" {
		return nil
	}
	var lo, hi *semver.Version
	loEx, hiEx := false, false
	for _, part := range strings.Split(r, ",") {
		m := galaxyClause.FindStringSubmatch(strings.TrimSpace(part))
		if m == nil {
			return fmt.Errorf("%q is not a version range: use ==, !=, >=, >, <=, < and versions such as 13.4.0, joined by commas", r)
		}
		if m[1] == "" {
			if err := checkBare(m[2]); err != nil {
				return err
			}
		}
		v, err := semver.NewVersion(m[2])
		if err != nil {
			return fmt.Errorf("%q is not a version range: %v", r, err)
		}
		if op := m[1]; op == "" || op == "==" || op == ">=" || op == ">" {
			if lo == nil || v.GreaterThan(lo) || (v.Equal(lo) && op == ">") {
				lo, loEx = v, op == ">"
			}
		}
		if op := m[1]; op == "" || op == "==" || op == "<=" || op == "<" {
			if hi == nil || v.LessThan(hi) || (v.Equal(hi) && op == "<") {
				hi, hiEx = v, op == "<"
			}
		}
	}
	if lo != nil && hi != nil && (lo.GreaterThan(hi) || (lo.Equal(hi) && (loEx || hiEx))) {
		return fmt.Errorf("%q can never match: no version is above %s and below %s", r, lo, hi)
	}
	return nil
}

// checkPythonRange checks a PEP 440 range such as ansible_core or a Python
// package's.
func checkPythonRange(r string) error {
	sp, err := pep440.ParseSpecifier(r)
	if err != nil {
		return fmt.Errorf("not a valid version range: %v", err)
	}
	if sp.Empty() {
		return fmt.Errorf("%q can never match", r)
	}
	return nil
}

// ValidTag reports whether s can be an image tag.
func ValidTag(s string) bool { return tagRE.MatchString(s) }

// Finding is one problem found in a File. Path names the key, for example
// "variants.legacy.base.image" or "steps[0].at".
type Finding struct {
	Path    string
	Message string
	Line    int // line in shale.yml, 0 when unknown (see WithLines)
}

// The shapes of the values that reach the Containerfile. Paths and package
// names are written into shell commands and COPY lines unquoted, so nothing
// outside these is accepted.
var (
	nameRE          = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	envKeyRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	labelKeyRE      = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	modePattern     = regexp.MustCompile(`^[0-7]{3,4}$`)
	pathRE          = regexp.MustCompile(`^[A-Za-z0-9/._+-]+$`)
	wordRE          = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)
	pythonVersionRE = regexp.MustCompile(`^3\.(0|[1-9][0-9]*)$`)
	validPlatforms  = []string{"linux/amd64", "linux/arm64"}
	// imageRE is a lower-case image name with no tag or digest; a registry
	// port is allowed only before a path.
	imageRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(:[0-9]+/[a-z0-9][a-z0-9._-]*)?(/[a-z0-9][a-z0-9._-]*)*$`)
	tagRE     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	variantRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	hostRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?$`)
	validAt   = []string{"base", "compile", "system", "python", "collections"}
)

type validator struct{ out []Finding }

func (v *validator) errf(path, format string, args ...any) {
	v.out = append(v.out, Finding{Path: path, Message: fmt.Sprintf(format, args...)})
}

// path checks a path that reaches the Containerfile. Empty means unset.
func (v *validator) path(key, p string, absolute bool) {
	switch {
	case p == "":
	case !pathRE.MatchString(p):
		v.errf(key, "%q may only contain letters, digits and / . _ - +", p)
	case absolute && !strings.HasPrefix(p, "/"):
		v.errf(key, "path must be absolute, got %q", p)
	}
}

// pkg checks an rpm package name. Empty means unset.
func (v *validator) pkg(key, name string) {
	if name != "" && !bindep.ValidName(name) {
		v.errf(key, "invalid package name %q", name)
	}
}

// Validate checks f and returns every finding. Each definition is checked as
// written, so a problem in the shared section is reported once, at its own
// line; what only holds after merging is checked per variant.
func Validate(f *File) []Finding {
	v := &validator{}
	if f.Schema != "shale/v1" {
		v.errf("schema", "schema must be shale/v1, got %q", f.Schema)
	}
	if f.Image != "" && !imageRE.MatchString(f.Image) {
		v.errf("image", "%q is not an image name: lower case, no tag (the tag comes from version:), for example ghcr.io/example/my-ee", f.Image)
	}
	if f.Version != "" && !ValidTag(f.Version) {
		v.errf("version", "%q is not a valid image tag: letters, digits and _ . - (not first), at most 128", f.Version)
	}
	for i, p := range f.Platforms {
		if slices.Contains(f.Platforms[:i], p) {
			v.errf(fmt.Sprintf("platforms[%d]", i), "duplicate platform %q", p)
		}
		if !slices.Contains(validPlatforms, p) {
			v.errf(fmt.Sprintf("platforms[%d]", i), "unsupported platform %q (use linux/amd64 or linux/arm64)", p)
		}
	}
	v.definition("", f.Shared)
	shared := cloneDef(f.Shared)
	applyDefaults(&shared)
	v.refs("", f.Shared, shared)
	if len(f.VariantOrder) == 0 {
		v.merged("", shared)
	}
	for _, name := range f.VariantOrder {
		vr := f.Variants[name]
		prefix := "variants." + name + "."
		if !variantRE.MatchString(name) {
			v.errf("variants."+name, "a variant name is part of the image tag: lower-case letters, digits and _ . - (not first)")
		}
		v.definition(prefix, vr.Definition)
		v.exclusions(prefix+"exclude.", f.Shared, vr)
		r, err := f.Merged(name)
		if err != nil {
			v.errf("variants."+name, "%v", err)
			continue
		}
		v.refs(prefix, vr.Definition, r.Def)
		v.merged(prefix, r.Def)
	}
	return v.out
}

// merged checks what only holds for a whole definition after merging.
func (v *validator) merged(prefix string, d Definition) {
	if d.Base.Image == "" {
		v.errf(prefix+"base.image", "required")
	}
	if d.AnsibleCore == "" {
		v.errf(prefix+"ansible_core", "required")
	}
	pkg, path := interpreterVersions(d.Python.Interpreter)
	for _, c := range []struct{ key, value, version string }{
		{"python.interpreter.package", d.Python.Interpreter.Package, pkg},
		{"python.interpreter.path", d.Python.Interpreter.Path, path},
	} {
		if c.version != "" && c.version != d.Python.Version {
			v.errf(prefix+"python", "python.version is %s but %s %s is Python %s; make them agree (python.version can be left out)", d.Python.Version, c.key, c.value, c.version)
		}
	}
	if msg := receptorMismatch(d); msg != "" {
		v.errf(prefix+"receptor.version", "%s", msg)
	}
}

// refs checks that what written names exists in merged: a collection's source
// is a server, a runtime package's repo is a repo.
func (v *validator) refs(prefix string, written, merged Definition) {
	for name, c := range written.Collections {
		if _, ok := merged.ServerNamed(c.Source); c.Source != "" && !ok {
			v.errf(prefix+"collections."+name+".source", "source %q is not the name of a server under galaxy.servers", c.Source)
		}
	}
	if written.System == nil {
		return
	}
	for i, p := range written.System.Runtime {
		if _, ok := merged.System.Repos[p.Repo]; p.Repo != "" && !ok {
			v.errf(fmt.Sprintf("%ssystem.runtime[%d].repo", prefix, i), "runtime package %q names repo %q, which is not defined under system.repos", p.Name, p.Repo)
		}
	}
}

// keyed checks the names and values of an env-like map: values stay on one line.
func (v *validator) keyed(key string, m map[string]string, keyRE *regexp.Regexp) {
	for k, val := range m {
		if !keyRE.MatchString(k) {
			v.errf(key, "invalid name %q", k)
		}
		if strings.ContainsAny(val, "\r\n") {
			v.errf(key+"."+k, "the value contains a newline")
		}
	}
}

// unique checks the keys used to merge lists. A variant may replace a
// shared entry, but two entries in one list are ambiguous.
func (v *validator) unique(seen map[string]bool, path, value string) {
	switch {
	case strings.TrimSpace(value) == "":
		v.errf(path, "required")
	case seen[value]:
		v.errf(path, "duplicate entry %q", value)
	}
	seen[value] = true
}

// definition checks one definition as written; prefix is "" or "variants.x.".
func (v *validator) definition(prefix string, d Definition) {
	for key, r := range map[string]string{"ansible_core": d.AnsibleCore, "ansible_runner": d.AnsibleRunner} {
		if err := cmp.Or(checkBare(r), checkPythonRange(r)); err != nil {
			v.errf(prefix+key, "%v", err)
		}
	}
	if ip := d.Python; ip != nil {
		if ip.Version != "" && !pythonVersionRE.MatchString(ip.Version) {
			v.errf(prefix+"python.version", "use a Python 3 major.minor version such as 3.11, or omit it to infer the version")
		}
		for name, r := range ip.Packages {
			if err := checkPythonRange(r); err != nil {
				v.errf(prefix+"python.packages."+name, "%v", err)
			}
		}
		if i := ip.Interpreter; i != nil {
			v.path(prefix+"python.interpreter.path", i.Path, true)
			v.pkg(prefix+"python.interpreter.package", i.Package)
			v.pkg(prefix+"python.interpreter.devel_package", i.DevelPackage)
		}
		v.keyed(prefix+"python.build_env", ip.BuildEnv, envKeyRE)
		if ip.Index != "" {
			if msg := checkIndex(ip.Index); msg != "" {
				v.errf(prefix+"python.index", "%s", msg)
			}
		}
	}
	v.keyed(prefix+"env", d.Env, envKeyRE)
	v.keyed(prefix+"labels", d.Labels, labelKeyRE)
	if o := d.Options; o != nil {
		v.path(prefix+"options.workdir", o.Workdir, true)
	}
	if u := d.User; u != nil {
		if u.Name != "" && !nameRE.MatchString(u.Name) {
			v.errf(prefix+"user.name", "invalid user name %q", u.Name)
		}
		v.path(prefix+"user.home", u.Home, true)
	}
	if d.Python != nil {
		for i, e := range d.Python.Exclude {
			if re, ok := strings.CutPrefix(e, "~"); ok {
				if _, err := regexp.Compile("^(?:" + re + ")"); err != nil {
					v.errf(fmt.Sprintf("%spython.exclude[%d]", prefix, i), "not a valid regular expression: %v", err)
				}
			}
		}
	}
	for name, c := range d.Collections {
		if galaxy.CheckName(name) != nil {
			v.errf(prefix+"collections."+name, "write collections as namespace.name, for example ansible.posix")
		}
		if err := CheckCollectionRange(c.Version); err != nil {
			v.errf(prefix+"collections."+name, "%v", err)
		}
	}
	if g := d.Galaxy; g != nil {
		names := map[string]bool{}
		for i, srv := range g.Servers {
			path := fmt.Sprintf("%sgalaxy.servers[%d]", prefix, i)
			v.unique(names, path+".name", srv.Name)
			u, err := url.Parse(srv.URL)
			switch {
			case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "":
				v.errf(path+".url", "use an HTTP or HTTPS URL such as https://galaxy.ansible.com/api/")
			case u.User != nil || u.RawQuery != "" || u.Fragment != "":
				v.errf(path+".url", "use a server URL without credentials, query or fragment. Set the Galaxy token in the environment")
			}
			for j, h := range srv.DownloadHosts {
				if !hostRE.MatchString(h) {
					v.errf(fmt.Sprintf("%sgalaxy.servers[%d].download_hosts[%d]", prefix, i, j), "write a host name such as cdn.example.com, without scheme or path, got %q", h)
				}
			}
		}
	}
	if sy := d.System; sy != nil {
		if sy.CryptoPolicy != "" && !wordRE.MatchString(sy.CryptoPolicy) {
			v.errf(prefix+"system.crypto_policy", "crypto_policy may only contain letters, digits and : _ -, got %q", sy.CryptoPolicy)
		}
		for n, r := range sy.Repos {
			key := prefix + "system.repos." + n
			if !nameRE.MatchString(n) {
				v.errf(key, "invalid repo name %q", n)
			}
			if (r.File == "") == (r.Package == "") {
				v.errf(key, "exactly one of file and package is required")
			}
			if r.File != "" && UnsafeProjectPath(r.File) {
				v.errf(key+".file", "file must be a relative path inside the project, got %q", r.File)
			}
			v.pkg(key+".package", r.Package)
		}
		names := map[string]bool{}
		for i, p := range sy.Runtime {
			path := fmt.Sprintf("%ssystem.runtime[%d]", prefix, i)
			v.unique(names, path, p.Name)
			v.pkg(path, p.Name)
		}
		for i, p := range sy.Compile {
			v.pkg(fmt.Sprintf("%ssystem.compile[%d]", prefix, i), p)
		}
	}
	files := map[string]bool{}
	for i, fe := range d.Files {
		p := fmt.Sprintf("%sfiles[%d]", prefix, i)
		set := 0
		for _, s := range []string{fe.Src, fe.Content, fe.Link} {
			if s != "" {
				set++
			}
		}
		if set != 1 {
			v.errf(p, "exactly one of src, content and link is required")
		}
		v.path(p+".dest", fe.Dest, true)
		v.unique(files, p+".dest", fe.Dest)
		v.path(p+".link", fe.Link, false)
		if fe.Src != "" && UnsafeProjectPath(fe.Src) {
			v.errf(p+".src", "src must be a relative path inside the project (no leading / and no ..), got %q", fe.Src)
		}
		if fe.Mode != "" && !modePattern.MatchString(fe.Mode) {
			v.errf(p+".mode", "mode must be octal such as \"0644\", got %q", fe.Mode)
		}
	}
	copies := map[string]bool{}
	for i, c := range d.CopyFrom {
		p := fmt.Sprintf("%scopy_from[%d]", prefix, i)
		if c.Image == "" || c.Src == "" {
			v.errf(p, "image and src are required")
		}
		v.path(p+".src", c.Src, false)
		v.path(p+".dest", c.Dest, true)
		v.unique(copies, p+".dest", c.Dest)
	}
	seen := map[string]bool{}
	for i, s := range d.Steps {
		p := fmt.Sprintf("%ssteps[%d]", prefix, i)
		v.unique(seen, p+".id", s.ID)
		if s.At != "" && !slices.Contains(validAt, s.At) {
			v.errf(p+".at", "at must be one of %s, got %q", strings.Join(validAt, ", "), s.At)
		}
		if (len(s.Run) == 0) == (len(s.Raw) == 0) {
			v.errf(p, "exactly one of run and raw is required")
		}
		for j, c := range s.Run {
			if err := CheckRunCommand(strings.TrimSpace(c)); err != nil {
				v.errf(fmt.Sprintf("%s.run[%d]", p, j), "%v", err)
			}
		}
	}
}

// receptorMismatch reports a receptor.version outside the receptorctl pin.
func receptorMismatch(d Definition) string {
	if d.Receptor == nil || d.Receptor.Version == "" || d.Python == nil {
		return ""
	}
	pin := strings.TrimSpace(d.Python.Packages["receptorctl"])
	if pin == "" {
		return ""
	}
	sp, err := pep440.ParseSpecifier(pin)
	if err != nil {
		return ""
	}
	v, err := pep440.Parse(strings.TrimPrefix(d.Receptor.Version, "v"))
	if err != nil || sp.Contains(v) {
		return ""
	}
	return fmt.Sprintf("receptor.version %s does not match the receptorctl pin %q", d.Receptor.Version, d.Python.Packages["receptorctl"])
}

// checkIndex says what is wrong with a python.index URL, or "".
func checkIndex(s string) string {
	u, err := url.Parse(s)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
		return fmt.Sprintf("python.index must be an http or https URL such as %s, got %q", DefaultIndex, s)
	case u.User != nil:
		return "python.index must not hold credentials: set SHALE_PYPI_TOKEN instead"
	case u.RawQuery != "" || u.Fragment != "":
		return fmt.Sprintf("python.index must be a plain URL without ? or #, got %q", s)
	}
	return ""
}
