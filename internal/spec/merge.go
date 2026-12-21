package spec

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
)

// DefaultPlatform is what a file without platforms: builds for, whatever
// machine shale runs on, so shale.lock does not depend on the host. It is what
// nearly every execution node runs.
const DefaultPlatform = "linux/amd64"

// Merged is one variant after merging with the shared definition and
// applying defaults. Def has no nil pointers.
type Merged struct {
	Name      string
	Platforms []string
	Def       Definition
}

// VariantNames returns the variant names in file order, or ["default"] when
// the file has no variants key.
func (f *File) VariantNames() []string {
	if len(f.VariantOrder) > 0 {
		return slices.Clone(f.VariantOrder)
	}
	return []string{"default"}
}

// Merged merges the named variant over the shared definition and applies
// defaults. It never modifies f.
func (f *File) Merged(name string) (*Merged, error) {
	var v *Variant
	if len(f.VariantOrder) == 0 {
		if name != "default" {
			return nil, fmt.Errorf("unknown variant %q (this file has no variants; the only image is \"default\")", name)
		}
		v = &Variant{}
	} else {
		var ok bool
		if v, ok = f.Variants[name]; !ok {
			return nil, fmt.Errorf("unknown variant %q (variants: %v)", name, f.VariantOrder)
		}
	}
	def := cloneDef(f.Shared)
	v.Exclude.apply(&def)
	overlay(&def, cloneDef(v.Definition))
	applyDefaults(&def)

	r := &Merged{
		Name:      name,
		Platforms: slices.Clone(f.Platforms),
		Def:       def,
	}
	if len(r.Platforms) == 0 {
		r.Platforms = []string{DefaultPlatform}
	}
	return r, nil
}

// cloneDef is a deep copy of d. A JSON round trip keeps nil and empty apart,
// which merging depends on.
func cloneDef(d Definition) Definition {
	b, err := json.Marshal(d)
	var c Definition
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		panic(err) // Definition holds only strings, numbers, lists and maps
	}
	return c
}

// overlay merges o into d: single values from o win when set, maps merge by
// key, lists append, and lists of objects replace in place on their key.
func overlay(d *Definition, o Definition) {
	if o.Base != nil {
		if d.Base == nil {
			d.Base = &Base{}
		}
		setStr(&d.Base.Image, o.Base.Image)
		if o.Base.Update != nil {
			d.Base.Update = o.Base.Update
		}
	}
	setStr(&d.AnsibleCore, o.AnsibleCore)
	setStr(&d.AnsibleRunner, o.AnsibleRunner)
	if o.Python != nil {
		if d.Python == nil {
			d.Python = &Python{}
		}
		if i := o.Python.Interpreter; i != nil {
			if d.Python.Interpreter == nil {
				d.Python.Interpreter = &Interpreter{}
			}
			setStr(&d.Python.Interpreter.Package, i.Package)
			setStr(&d.Python.Interpreter.Path, i.Path)
			setStr(&d.Python.Interpreter.DevelPackage, i.DevelPackage)
			if i.SetDefault != nil {
				d.Python.Interpreter.SetDefault = i.SetDefault
			}
		}
		setStr(&d.Python.Index, o.Python.Index)
		setStr(&d.Python.Version, o.Python.Version)
		d.Python.Packages = mergeMap(d.Python.Packages, o.Python.Packages)
		d.Python.Exclude = appendUnique(d.Python.Exclude, o.Python.Exclude)
		d.Python.BuildEnv = mergeMap(d.Python.BuildEnv, o.Python.BuildEnv)
	}
	d.Collections = mergeMap(d.Collections, o.Collections)
	if o.Galaxy != nil {
		if d.Galaxy == nil {
			d.Galaxy = &Galaxy{}
		}
		d.Galaxy.Servers = mergeKeyed(d.Galaxy.Servers, o.Galaxy.Servers, func(s GalaxyServer) string { return s.Name })
		d.Galaxy.Strip = appendUnique(d.Galaxy.Strip, o.Galaxy.Strip)
	}
	if o.System != nil {
		if d.System == nil {
			d.System = &System{}
		}
		d.System.Repos = mergeMap(d.System.Repos, o.System.Repos)
		d.System.Runtime = mergeKeyed(d.System.Runtime, o.System.Runtime, func(p SystemPkg) string { return p.Name })
		d.System.Compile = appendUnique(d.System.Compile, o.System.Compile)
		d.System.Exclude = appendUnique(d.System.Exclude, o.System.Exclude)
		setStr(&d.System.CryptoPolicy, o.System.CryptoPolicy)
	}
	if o.Receptor != nil {
		if d.Receptor == nil {
			d.Receptor = &Receptor{}
		}
		setStr(&d.Receptor.Version, o.Receptor.Version)
		setStr(&d.Receptor.Image, o.Receptor.Image)
	}
	d.CopyFrom = mergeKeyed(d.CopyFrom, o.CopyFrom, func(c CopyFrom) string { return c.Dest })
	d.Files = mergeKeyed(d.Files, o.Files, func(e FileEntry) string { return e.Dest })
	if o.User != nil {
		if d.User == nil {
			d.User = &User{}
		}
		setStr(&d.User.Name, o.User.Name)
		if o.User.UID != nil {
			d.User.UID = o.User.UID
		}
		setStr(&d.User.Home, o.User.Home)
	}
	d.Env = mergeMap(d.Env, o.Env)
	d.Labels = mergeMap(d.Labels, o.Labels)
	if o.Options != nil {
		if d.Options == nil {
			d.Options = &Options{}
		}
		setStr(&d.Options.Workdir, o.Options.Workdir)
		if o.Options.RelaxPasswdPermissions != nil {
			d.Options.RelaxPasswdPermissions = o.Options.RelaxPasswdPermissions
		}
	}
	d.Steps = mergeKeyed(d.Steps, o.Steps, func(s Step) string { return s.ID })
	if o.Test != nil {
		if d.Test == nil {
			d.Test = &Test{}
		}
		d.Test.Commands = appendUnique(d.Test.Commands, o.Test.Commands)
	}
}

func setStr(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func mergeMap[V any](dst, src map[string]V) map[string]V {
	if dst == nil && len(src) > 0 {
		dst = map[string]V{}
	}
	maps.Copy(dst, src)
	return dst
}

func appendUnique(dst, src []string) []string {
	for _, s := range src {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}

// mergeKeyed appends src to dst; an entry whose key matches one already in
// dst replaces it in place.
func mergeKeyed[T any](dst, src []T, key func(T) string) []T {
	for _, e := range src {
		i := slices.IndexFunc(dst, func(x T) bool { return key(x) == key(e) })
		if i >= 0 {
			dst[i] = e
		} else {
			dst = append(dst, e)
		}
	}
	return dst
}

var (
	pythonPackage = regexp.MustCompile(`^python(3\.\d+)$`)
	pythonPath    = regexp.MustCompile(`/python(3\.\d+)$`)
)

// interpreterVersions are the Python versions python.interpreter's package
// (python3.11) and path (/usr/bin/python3.11) name, "" where one names none.
func interpreterVersions(ip *Interpreter) (fromPackage, fromPath string) {
	if m := pythonPackage.FindStringSubmatch(ip.Package); m != nil {
		fromPackage = m[1]
	}
	if m := pythonPath.FindStringSubmatch(ip.Path); m != nil {
		fromPath = m[1]
	}
	return fromPackage, fromPath
}

func applyDefaults(d *Definition) {
	if d.Base == nil {
		d.Base = &Base{}
	}
	if d.Base.Update == nil {
		d.Base.Update = new(bool)
	}
	if d.Python == nil {
		d.Python = &Python{}
	}
	if d.Python.Interpreter == nil {
		d.Python.Interpreter = &Interpreter{}
	}
	ip := d.Python.Interpreter
	if ip.Path == "" {
		ip.Path = "/usr/bin/python3"
		if pythonPackage.MatchString(ip.Package) {
			ip.Path = "/usr/bin/" + ip.Package
		}
	}
	if ip.DevelPackage == "" {
		if ip.Package != "" {
			ip.DevelPackage = ip.Package + "-devel"
		} else {
			ip.DevelPackage = "python3-devel"
		}
	}
	if ip.SetDefault == nil {
		ip.SetDefault = new(bool)
	}
	if d.Python.Version == "" {
		pkg, path := interpreterVersions(ip)
		d.Python.Version = cmp.Or(pkg, path)
	}
	if d.Python.Index == "" {
		d.Python.Index = DefaultIndex
	}
	if d.Python.Packages == nil {
		d.Python.Packages = map[string]string{}
	}
	if d.Python.BuildEnv == nil {
		d.Python.BuildEnv = map[string]string{}
	}
	if d.Collections == nil {
		d.Collections = map[string]CollectionReq{}
	}
	if d.Galaxy == nil {
		d.Galaxy = &Galaxy{}
	}
	// galaxy.ansible.com is the server only when shale.yml names none; a list
	// of servers is the whole list.
	if len(d.Galaxy.Servers) == 0 {
		d.Galaxy.Servers = append(d.Galaxy.Servers, GalaxyServer{Name: "galaxy", URL: "https://galaxy.ansible.com/api/"})
	}
	if d.System == nil {
		d.System = &System{}
	}
	if d.System.Repos == nil {
		d.System.Repos = map[string]Repo{}
	}
	if d.Receptor == nil {
		d.Receptor = &Receptor{}
	}
	if d.Receptor.Image == "" {
		d.Receptor.Image = "quay.io/ansible/receptor"
	}
	if d.User == nil {
		d.User = &User{}
	}
	if d.User.UID == nil {
		uid := 1000
		d.User.UID = &uid
	}
	if d.User.Home == "" {
		d.User.Home = "/runner"
	}
	if d.Env == nil {
		d.Env = map[string]string{}
	}
	if d.Labels == nil {
		d.Labels = map[string]string{}
	}
	if d.Options == nil {
		d.Options = &Options{}
	}
	if d.Options.Workdir == "" {
		d.Options.Workdir = "/runner"
	}
	if d.Options.RelaxPasswdPermissions == nil { // true is ansible-builder's default
		t := true
		d.Options.RelaxPasswdPermissions = &t
	}
	for i := range d.Steps {
		if d.Steps[i].At == "" {
			d.Steps[i].At = "system"
		}
	}
	for i := range d.Files {
		if d.Files[i].Mode == "" {
			d.Files[i].Mode = "0644"
		}
	}
	if d.Test == nil {
		d.Test = &Test{}
	}
}

// ServerNamed finds the Galaxy server called name. The first one with that
// name wins.
// Serves reports whether rawURL may be downloaded for s: on s's scheme, and
// on its host or one of its download_hosts.
func (s GalaxyServer) Serves(rawURL string) bool {
	u, err := url.Parse(rawURL)
	su, serr := url.Parse(s.URL)
	return err == nil && serr == nil && u.Scheme == su.Scheme && (u.Host == su.Host || slices.Contains(s.DownloadHosts, u.Host))
}

func (d Definition) ServerNamed(name string) (GalaxyServer, bool) {
	i := slices.IndexFunc(d.Galaxy.Servers, func(g GalaxyServer) bool { return g.Name == name })
	if i < 0 {
		return GalaxyServer{}, false
	}
	return d.Galaxy.Servers[i], true
}
