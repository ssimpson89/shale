package spec

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// ParseFile reads and parses the shale.yml at path.
func ParseFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func TestParseReferenceAndExample(t *testing.T) {
	ref, err := ParseFile("../../docs/shale.yml.reference")
	if err != nil {
		t.Fatalf("shale.yml.reference: %v", err)
	}
	if fs := Validate(ref); len(fs) != 0 {
		t.Errorf("shale.yml.reference: %+v", fs)
	}
	f, err := ParseFile("../../examples/ascender/shale.yml")
	if err != nil {
		t.Fatalf("example: %v", err)
	}
	if want := []string{"default", "legacy"}; !reflect.DeepEqual(f.VariantOrder, want) {
		t.Errorf("VariantOrder = %v, want %v", f.VariantOrder, want)
	}
	if n := len(f.Variants["default"].Collections); n != 13 {
		t.Errorf("default collections = %d, want 13", n)
	}
	if n := len(f.Variants["legacy"].Collections); n != 12 {
		t.Errorf("legacy collections = %d, want 12", n)
	}
	if n := len(f.Shared.Python.Packages); n != 14 {
		t.Errorf("shared packages = %d, want 14", n)
	}
	if got := f.Shared.System.Runtime[11].Name; got != "terraform" {
		t.Errorf("Runtime[11].Name = %q, want terraform", got)
	}
	if got, want := f.Variants["legacy"].System.Runtime[0], (SystemPkg{Name: "python3.11-rpm", Repo: "epel"}); got != want {
		t.Errorf("legacy Runtime[0] = %+v, want %+v", got, want)
	}
	if n := len(f.Shared.Steps[1].Run); n != 1 {
		t.Errorf("Steps[1].Run = %d entries, want 1", n)
	}
	if v, ok := f.Shared.Python.Packages["boto3"]; !ok || v != "" {
		t.Errorf("boto3 = %q, %v; want empty and present", v, ok)
	}
}

func TestParseRejectsAnchors(t *testing.T) {
	docs := map[string]string{
		"anchor and alias": "schema: shale/v1\nenv: &a\n  X: \"1\"\nlabels: *a\n",
		"merge key":        "schema: shale/v1\nenv:\n  <<: {X: \"1\"}\n",
	}
	for name, doc := range docs {
		_, err := Parse([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), "anchors") {
			t.Errorf("%s: err = %v, want message containing anchors", name, err)
		}
	}
}

func TestParseRejectsUnknownKey(t *testing.T) {
	_, err := Parse([]byte("schema: shale/v1\ncolections:\n  a.b: \"1\"\n"))
	if err == nil {
		t.Fatal("want error")
	}
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 2 {
		t.Fatalf("err = %#v, want ParseError at line 2", err)
	}
	if want := `shale.yml:2: colections: unknown key (did you mean collections?)`; err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
}

func TestParseRejectsUnknownNestedKey(t *testing.T) {
	_, err := Parse([]byte("schema: shale/v1\nvariants:\n  a:\n    python:\n      verison: \"3\"\n"))
	if want := `shale.yml:5: variants.a.python.verison: unknown key (did you mean version?)`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// The mistakes people bring from ansible-builder get plain words and an
// example, never Go type names.
func TestParseShapeErrors(t *testing.T) {
	for y, want := range map[string]string{
		"collections:\n  - name: community.general\n": "shale.yml:3: collections is a map, not a list, for example:\n  collections:\n    community.general: \">=9\"",
		"python:\n  packages:\n    - boto3\n":         "shale.yml:4: python.packages is a map, not a list, for example:\n  packages:\n    boto3: \">=1.34\"",
		"platforms: amd64\n":                          "shale.yml:2: platforms is a list, not a single value, for example:\n  platforms: [linux/amd64]",
		"variants:\n  a:\n    base: rocky\n":          "shale.yml:4: variants.a.base is a map, not a single value, for example:\n  base:\n    image: rockylinux/rockylinux:10",
	} {
		_, err := Parse([]byte("schema: shale/v1\n" + y))
		if err == nil || err.Error() != want {
			t.Errorf("%q:\n got %v\nwant %s", y, err, want)
		}
	}
}

func TestParseCollectionForms(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\ncollections:\n  ansible.posix: \"2.2.2\"\n  my.coll:\n    version: \"1.4.0\"\n    source: https://hub/\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Shared.Collections["ansible.posix"]; got != (CollectionReq{Version: "2.2.2"}) {
		t.Errorf("short form = %+v", got)
	}
	if got := f.Shared.Collections["my.coll"]; got != (CollectionReq{Version: "1.4.0", Source: "https://hub/"}) {
		t.Errorf("long form = %+v", got)
	}
}

func TestParseRunStringOrList(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nsteps:\n  - id: a\n    run: a\n  - id: b\n    run: [x, y]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Shared.Steps[0].Run; !reflect.DeepEqual([]string(got), []string{"a"}) {
		t.Errorf("string run = %v", got)
	}
	if got := f.Shared.Steps[1].Run; !reflect.DeepEqual([]string(got), []string{"x", "y"}) {
		t.Errorf("list run = %v", got)
	}
}

func TestParseWithoutVariants(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nansible_core: \">=2.20\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.VariantOrder) != 0 || f.Shared.AnsibleCore != ">=2.20" {
		t.Errorf("got %+v", f)
	}
}

func TestParseStrictDecodeCoversSteps(t *testing.T) {
	_, err := Parse([]byte("schema: shale/v1\nsteps:\n  - id: a\n    bogus: 1\n"))
	if want := `shale.yml:4: steps[0].bogus: unknown key`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestParseRefusesTokenEnv(t *testing.T) {
	_, err := Parse([]byte("schema: shale/v1\nbase: {image: rockylinux/rockylinux:10}\nansible_core: \">=2.20\"\ngalaxy:\n  servers:\n    - name: hub\n      url: https://hub.example.com/api/\n      token_env: GITHUB_TOKEN\n"))
	if err == nil || !strings.Contains(err.Error(), "token_env") {
		t.Errorf("err = %v", err)
	}
}

func TestParseRefusesSeveralDocuments(t *testing.T) {
	_, err := Parse([]byte("schema: shale/v1\n---\nschema: shale/v1\n"))
	if err == nil || err.Error() != "shale.yml: more than one YAML document; shale.yml must hold exactly one" {
		t.Errorf("err = %v", err)
	}
	if _, err := Parse([]byte("---\nschema: shale/v1\nbase: {image: x}\nansible_core: \">=2\"\n")); err != nil {
		t.Errorf("a leading --- is one document: %v", err)
	}
}
