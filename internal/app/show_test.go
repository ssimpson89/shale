package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
)

const twoVariants = `schema: shale/v1
base: {image: rockylinux/rockylinux:9}
ansible_core: ">=2.18"
collections:
  amazon.aws: "9.5.0"
  community.general: "13.4.0"
  ansible.posix: "2.2.2"
variants:
  default:
    collections:
      community.proxmox: "2.0.0"
  legacy:
    ansible_core: ">=2.16.14,<2.17"
    collections:
      community.general: "11.4.9"
`

func open(t *testing.T, y string) *Workspace {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestListCollectionsExample(t *testing.T) {
	ws := open(t, twoVariants)
	tb, err := listSection(ws, "collections", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tb.Columns, ",") != "NAME,DEFAULT,LEGACY" || len(tb.Rows) != 4 {
		t.Fatalf("%v %v", tb.Columns, tb.Rows)
	}
	row := func(tb Table, name string) []string {
		for _, r := range tb.Rows {
			if r[0] == name {
				return r
			}
		}
		t.Fatalf("no row %s", name)
		return nil
	}
	if r := row(tb, "community.proxmox"); r[1] != "2.0.0" || r[2] != "-" {
		t.Errorf("proxmox row %v", r)
	}
	if r := row(tb, "community.general"); r[1] != "13.4.0" || r[2] != "11.4.9" {
		t.Errorf("general row %v", r)
	}

	// A lock adds transitive collections and shows pinned versions.
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{
		"default": {Collections: []lock.CollectionLock{
			{Name: "community.library_inventory_filtering_v1", Version: "1.1.1"},
			{Name: "amazon.aws", Version: "9.5.1"},
		}},
	}}
	tb, _ = listSection(ws, "collections", "")
	if len(tb.Rows) != 5 {
		t.Fatalf("rows %v", tb.Rows)
	}
	if r := row(tb, "community.library_inventory_filtering_v1"); r[1] != "1.1.1" || r[2] != "-" {
		t.Errorf("transitive row %v", r)
	}
	if r := row(tb, "amazon.aws"); r[1] != "9.5.1" {
		t.Errorf("locked version row %v", r)
	}
	tb, _ = listSection(ws, "collections", "legacy")
	if strings.Join(tb.Columns, ",") != "NAME,LEGACY" {
		t.Errorf("columns %v", tb.Columns)
	}
	if _, err := listSection(ws, "bogus", ""); err == nil {
		t.Error("unknown section must fail")
	}
}

func TestListOtherSections(t *testing.T) {
	ws := open(t, twoVariants+"system:\n  runtime: [rsync]\n  compile: [gcc]\npython:\n  packages:\n    jmespath: \">=1\"\n")
	for _, s := range []string{"python", "system"} {
		tb, err := listSection(ws, s, "")
		if err != nil || len(tb.Rows) == 0 {
			t.Fatalf("%s: %v %v", s, tb, err)
		}
	}
	tb, _ := listSection(ws, "system", "")
	var rows []string
	for _, r := range tb.Rows {
		rows = append(rows, strings.Join(r, " "))
	}
	// The baseline every image gets is listed as built-in.
	if want := "gcc compile compile|git-core built-in built-in|openssh-clients built-in built-in|rsync runtime runtime"; strings.Join(rows, "|") != want {
		t.Errorf("system rows %q, want %q", strings.Join(rows, "|"), want)
	}
	got, err := Sources(ws, "openssh-clients", "legacy")
	if err != nil || len(got) != 1 || got[0].Source != "built-in (every image)" {
		t.Errorf("sources of a built-in: %+v, %v", got, err)
	}
}

func TestSourcesRsync(t *testing.T) {
	ws := open(t, twoVariants)
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{
		"default": {System: lock.SystemLock{Runtime: []lock.PackageSource{
			{Name: "rsync", Sources: []string{"shale.yml", "collection ansible.posix 2.2.2"}},
			{Name: "git", Sources: []string{"shale.yml"}},
		}}},
	}}
	got, err := Sources(ws, "rsync", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Source != "shale.yml" || got[1].Source != "collection ansible.posix 2.2.2" || got[0].Variant != "default" || got[0].Name != "rsync" {
		t.Fatalf("%+v", got)
	}
	if _, err := Sources(ws, "nothing-here", ""); err == nil {
		t.Error("unknown name must fail")
	}
}

func TestShowOverview(t *testing.T) {
	ws := open(t, twoVariants+"system:\n  runtime: [rsync]\npython:\n  packages:\n    jmespath: \">=1\"\n")
	o, err := Show(ws, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Variants.Rows) != 2 || o.Variants.Rows[1][0] != "legacy" || o.Variants.Rows[1][2] != ">=2.16.14,<2.17" {
		t.Errorf("variants %v", o.Variants.Rows)
	}
	if strings.Join(o.Packages.Columns, ",") != "KIND,NAME,DEFAULT,LEGACY" {
		t.Errorf("columns %v", o.Packages.Columns)
	}
	var kinds []string
	for _, r := range o.Packages.Rows {
		kinds = append(kinds, r[0])
	}
	if got := strings.Join(kinds, ","); got != "collections,collections,collections,collections,python,system,system,system" {
		t.Errorf("kinds %s", got)
	}
	o, err = Show(ws, "legacy")
	if err != nil || len(o.Variants.Rows) != 1 || strings.Join(o.Packages.Columns, ",") != "KIND,NAME,LEGACY" {
		t.Errorf("one variant: %v %+v", err, o)
	}
	if _, err := Show(ws, "nope"); err == nil {
		t.Error("unknown variant must fail")
	}
}

func listSection(ws *Workspace, sec, variant string) (Table, error) {
	vs, err := variantsFor(ws, variant)
	if err != nil {
		return Table{}, err
	}
	return section(ws, sec, vs)
}

func TestListPythonUsesSortedFirstPlatform(t *testing.T) {
	ws := open(t, twoVariants)
	pin := func(v string) *lock.PythonLock {
		return &lock.PythonLock{Wheels: []lock.PythonPin{{Name: "requests", Version: v}}}
	}
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{
		"default": {Python: map[string]*lock.PythonLock{"linux/arm64": pin("2.0"), "linux/amd64": pin("1.0")}},
	}}
	for i := 0; i < 20; i++ {
		tb, err := listSection(ws, "python", "default")
		if err != nil || len(tb.Rows) != 1 || tb.Rows[0][1] != "1.0" {
			t.Fatalf("%v %v", tb, err)
		}
	}
}
