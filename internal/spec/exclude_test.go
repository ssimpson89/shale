package spec

import "testing"

const excludeYML = `schema: shale/v1
base: {image: x}
ansible_core: ">=2.16"
collections: {community.general: "13.0.0"}
python: {packages: {Foo_Bar: ">=1"}}
system: {runtime: [rsync, sudo], compile: [rsync, gcc]}
variants:
  default: {}
  legacy:
    exclude:
      collections: [community.general]
      python: [foo-bar]
      system: [rsync]
`

func TestVariantExclusions(t *testing.T) {
	f, err := Parse([]byte(excludeYML))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) > 0 {
		t.Fatal(fs)
	}
	r, _ := f.Merged("legacy")
	d := r.Def
	if len(d.Collections) != 0 || len(d.Python.Packages) != 0 || len(d.System.Runtime) != 1 || d.System.Runtime[0].Name != "sudo" || len(d.System.Compile) != 1 || d.System.Compile[0] != "gcc" {
		t.Fatalf("legacy: %+v", d)
	}
	r, _ = f.Merged("default")
	if len(r.Def.Collections) != 1 || len(r.Def.Python.Packages) != 1 || len(r.Def.System.Runtime) != 2 || len(r.Def.System.Compile) != 2 {
		t.Fatal("shared requirements changed")
	}
	for _, tail := range []string{"    system: {runtime: [rsync]}", "  other: {exclude: {python: [typo]}}"} {
		f, err := Parse([]byte(excludeYML + tail))
		if err != nil || len(Validate(f)) == 0 {
			t.Fatalf("expected validation error for %s, parse: %v", tail, err)
		}
	}
}
