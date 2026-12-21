package spec

import (
	"reflect"
	"testing"
)

const examplePath = "../../examples/ascender/shale.yml"

func stepIDs(r *Merged) []string {
	var ids []string
	for _, s := range r.Def.Steps {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestMergedExampleLegacy(t *testing.T) {
	f, err := ParseFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("legacy")
	if err != nil {
		t.Fatal(err)
	}
	d := r.Def
	if d.Base.Image != "rockylinux/rockylinux:9-minimal" {
		t.Errorf("base = %+v", *d.Base)
	}
	if d.Base.Update == nil || !*d.Base.Update {
		t.Errorf("Base.Update should be inherited true")
	}
	if n := len(d.System.Runtime); n != 14 || d.System.Runtime[13].Name != "python3.11-rpm" {
		t.Errorf("runtime = %d entries, want 14 ending python3.11-rpm", n)
	}
	if d.Python.Version != "3.11" {
		t.Errorf("Python.Version = %q", d.Python.Version)
	}
	if n := len(d.Python.Packages); n != 14 {
		t.Errorf("packages = %d, want 14", n)
	}
	if _, ok := d.Python.Packages["mitogen"]; ok {
		t.Error("mitogen must not be in legacy")
	}
	if want := []string{"git-lfs", "user-site"}; !reflect.DeepEqual(stepIDs(r), want) {
		t.Errorf("steps = %v", stepIDs(r))
	}
	if d.Python.Interpreter.Path != "/usr/bin/python3.11" || d.Python.Interpreter.DevelPackage != "python3.11-devel" {
		t.Errorf("interpreter = %+v", *d.Python.Interpreter)
	}
}

func TestMergedExampleDefault(t *testing.T) {
	f, err := ParseFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	d := r.Def
	rt := d.System.Runtime
	if len(rt) != 15 || rt[13].Name != "python3-rpm" || rt[14].Name != "python-unversioned-command" {
		t.Errorf("runtime = %v", rt)
	}
	if len(d.Python.Packages) != 15 || d.Python.Packages["mitogen"] != "==0.3.55" {
		t.Errorf("packages = %d", len(d.Python.Packages))
	}
	if want := []string{"git-lfs", "user-site", "mitogen-strategy"}; !reflect.DeepEqual(stepIDs(r), want) {
		t.Errorf("steps = %v", stepIDs(r))
	}
	if d.Python.Version != "" {
		t.Errorf("Python.Version = %q, want empty", d.Python.Version)
	}
	if d.Python.Interpreter.Path != "/usr/bin/python3" || d.Python.Interpreter.DevelPackage != "python3-devel" {
		t.Errorf("interpreter = %+v", *d.Python.Interpreter)
	}
	last := d.Galaxy.Servers[len(d.Galaxy.Servers)-1]
	if last.Name != "galaxy" || last.URL != "https://galaxy.ansible.com/api/" {
		t.Errorf("last server = %+v", last)
	}
	if d.Options.RelaxPasswdPermissions == nil || *d.Options.RelaxPasswdPermissions {
		t.Error("relax_passwd_permissions should stay false from the file")
	}
	if d.Options.Workdir != "/runner" {
		t.Errorf("options = %+v", *d.Options)
	}
	if d.Receptor.Image != "quay.io/ansible/receptor" || d.Receptor.Version != "1.6.8" {
		t.Errorf("receptor = %+v", *d.Receptor)
	}
	if *d.User.UID != 1000 || d.User.Home != "/runner" {
		t.Errorf("user = %+v", *d.User)
	}
	if d.Files[0].Mode != "0440" || d.Files[1].Mode != "0644" {
		t.Errorf("modes = %q %q", d.Files[0].Mode, d.Files[1].Mode)
	}
	for _, s := range d.Steps {
		if s.At != "system" && s.At != "python" {
			t.Errorf("step %s at %q", s.ID, s.At)
		}
	}
	if !reflect.DeepEqual(r.Platforms, []string{"linux/amd64", "linux/arm64"}) {
		t.Errorf("platforms = %v", r.Platforms)
	}
}

func TestMergedDefaultsWithoutVariants(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nbase:\n  image: rockylinux/rockylinux:10\nansible_core: \">=2.20\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.VariantNames(); !reflect.DeepEqual(got, []string{"default"}) {
		t.Fatalf("VariantNames = %v", got)
	}
	r, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	if want := "linux/amd64"; len(r.Platforms) != 1 || r.Platforms[0] != want {
		t.Errorf("platforms = %v, want [%s]", r.Platforms, want)
	}
	if *r.Def.Base.Update {
		t.Error("Base.Update default should be false")
	}
	if _, err := f.Merged("nope"); err == nil {
		t.Error("unknown variant should error")
	}
}

func TestMergedReplaceByKey(t *testing.T) {
	src := `schema: shale/v1
base: {image: x}
ansible_core: ">=2.20"
files:
  - {link: /usr/bin/podman-remote, dest: /usr/bin/podman}
  - {content: a, dest: /etc/a}
steps:
  - {id: git-lfs, run: git lfs install}
  - {id: user-site, run: one}
variants:
  v:
    steps:
      - {id: user-site, at: python, run: two}
    files:
      - {content: b, dest: /etc/a}
`
	f, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("v")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Def.Steps) != 2 || r.Def.Steps[1].ID != "user-site" || r.Def.Steps[1].Run[0] != "two" || r.Def.Steps[1].At != "python" {
		t.Errorf("steps = %+v", r.Def.Steps)
	}
	if len(r.Def.Files) != 2 || r.Def.Files[1].Content != "b" {
		t.Errorf("files = %+v", r.Def.Files)
	}
	// Resolving must not alter the parsed File.
	if len(f.Shared.Steps) != 2 || f.Shared.Steps[1].Run[0] != "one" {
		t.Errorf("shared steps mutated: %+v", f.Shared.Steps)
	}
}

func TestUserGalaxyServerWinsOverDefault(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ngalaxy:\n  servers:\n    - name: galaxy\n      url: https://proxy.example.com/api/\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r.Def.Galaxy.Servers); n != 1 {
		t.Fatalf("servers = %+v, want only the user's", r.Def.Galaxy.Servers)
	}
	gs, ok := r.Def.ServerNamed("galaxy")
	if !ok || gs.URL != "https://proxy.example.com/api/" {
		t.Errorf("galaxy = %+v", gs)
	}
	if _, ok := r.Def.ServerNamed("nope"); ok {
		t.Error("unknown name resolved")
	}
}

func TestVersionedInterpreterDefaultsAndVariantOverrides(t *testing.T) {
	f, err := Parse([]byte(`schema: shale/v1
base: {image: rockylinux/rockylinux:9}
ansible_core: ">=2.16,<2.17"
python:
  interpreter: {package: python3.11}
files: [{content: shared, dest: /etc/config}]
variants:
  default: {}
  custom:
    python:
      interpreter: {path: /opt/python3.11}
    files: [{content: custom, dest: /etc/config}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) != 0 {
		t.Fatal(fs)
	}
	for name, path := range map[string]string{"default": "/usr/bin/python3.11", "custom": "/opt/python3.11"} {
		r, err := f.Merged(name)
		if err != nil {
			t.Fatal(err)
		}
		py := r.Def.Python
		if py.Version != "3.11" || py.Interpreter.Path != path || py.Interpreter.DevelPackage != "python3.11-devel" {
			t.Errorf("%s: %+v", name, py)
		}
		if len(r.Def.Files) != 1 || (name == "custom" && r.Def.Files[0].Content != "custom") {
			t.Errorf("files: %+v", r.Def.Files)
		}
	}
}
