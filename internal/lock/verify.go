package lock

import (
	"fmt"
	"slices"

	"github.com/Masterminds/semver/v3"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/spec"
)

// Verify reports the first thing in l that shale.yml rules out, such as a
// collection downloaded from a host that is not its server's, or a base image
// that is not base.image. Only variants whose inputs hash matches shale.yml are
// checked: a stale variant is resolved again before anything uses it. shale
// writes shale.lock only from shale.yml, so a finding means the file was edited by
// hand or tampered with.
func Verify(f *spec.File, l *Lock) error {
	if l == nil {
		return nil
	}
	for _, name := range f.VariantNames() {
		vl := l.Variants[name]
		r, err := f.Merged(name)
		if vl == nil || err != nil || InputsHash(r) != vl.InputsHash {
			continue
		}
		if err := verifyVariant(r.Def, vl); err != nil {
			return fmt.Errorf("shale.lock does not agree with shale.yml for variant %s: %w. shale.lock was edited by hand or tampered with: delete it and run shale check --fix", name, err)
		}
	}
	return nil
}

func verifyVariant(d spec.Definition, vl *VariantLock) error {
	if vl.Base.Ref != d.Base.Image {
		return fmt.Errorf("base image %q is not base.image %q", vl.Base.Ref, d.Base.Image)
	}
	want := map[string]string{}
	if d.Receptor.Version != "" {
		want["receptor"] = d.Receptor.Image + ":v" + d.Receptor.Version
	}
	for _, cf := range d.CopyFrom {
		want["copy_from:"+cf.Dest] = cf.Image
	}
	for k, ref := range want {
		if vl.Images[k].Ref != ref {
			return fmt.Errorf("image %s is %q, not %q", k, vl.Images[k].Ref, ref)
		}
	}
	for k := range vl.Images {
		if _, ok := want[k]; !ok {
			return fmt.Errorf("image %s is not in shale.yml", k)
		}
	}
	sp, err := pep440.ParseSpecifier(d.AnsibleCore)
	if v, verr := pep440.Parse(vl.AnsibleCore); err != nil || verr != nil || !sp.Contains(v) {
		return fmt.Errorf("ansible-core %q is outside ansible_core %q", vl.AnsibleCore, d.AnsibleCore)
	}
	for _, c := range vl.Collections {
		if err := CheckCollection(c, d); err != nil {
			return err
		}
	}
	py := d.Python.Version
	if py == "" {
		py = vl.BaseFacts.DefaultPython
	}
	for plat, pl := range vl.Python {
		if py != "" && pl.PythonVersion != py {
			return fmt.Errorf("python %s is for Python %s, not %s", plat, pl.PythonVersion, py)
		}
	}
	return nil
}

// CheckCollection reports a locked collection that d rules out: its server
// is not under galaxy.servers, its download URL is not on that server's
// scheme and host (or one of its download_hosts), or, when shale.yml asks for it, its version is outside the
// range. The resolver applies it too, so shale never writes what it would
// refuse to read.
func CheckCollection(c CollectionLock, d spec.Definition) error {
	srv, ok := d.ServerNamed(c.Server)
	if !ok {
		return fmt.Errorf("collection %s: server %q is not under galaxy.servers", c.Name, c.Server)
	}
	if !srv.Serves(c.URL) {
		return fmt.Errorf("collection %s: download URL %s is not on server %s (%s); shale downloads a collection only from its server's own host, or from a host listed under that server's download_hosts in shale.yml", c.Name, c.URL, srv.Name, srv.URL)
	}
	if !slices.Contains(c.RequiredBy, "shale.yml") {
		return nil
	}
	req, ok := d.Collections[c.Name]
	if !ok {
		return fmt.Errorf("collection %s is marked as asked for by shale.yml, which does not list it", c.Name)
	}
	cons, err := semver.NewConstraint(spec.NormalizeConstraint(req.Version))
	v, verr := semver.NewVersion(c.Version)
	if err != nil || verr != nil || !cons.Check(v) {
		return fmt.Errorf("collection %s %s is outside %q", c.Name, c.Version, req.Version)
	}
	return nil
}
