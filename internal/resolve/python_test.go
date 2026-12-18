package resolve

import (
	"os"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

func parseExample(t *testing.T) *spec.File {
	t.Helper()
	data, err := os.ReadFile("../../examples/ascender/shale.yml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := spec.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func find(reqs []lock.Requirement, line string) (lock.Requirement, int) {
	n := 0
	var got lock.Requirement
	for _, r := range reqs {
		if r.Line == line {
			got = r
			n++
		}
	}
	return got, n
}

func TestPythonRequirementsExample(t *testing.T) {
	r, err := parseExample(t).Merged("legacy")
	if err != nil {
		t.Fatal(err)
	}
	cols := []lock.CollectionLock{{Name: "amazon.aws", Version: "9.5.0", Python: []lock.Requirement{
		{Line: "pyyaml", Source: "collection amazon.aws 9.5.0"},
		{Line: "boto3>=1.28.0", Source: "collection amazon.aws 9.5.0"},
		{Line: "tox", Source: "collection amazon.aws 9.5.0"},
	}}}
	got := PythonRequirements(r, "2.16.14", cols)

	if _, n := find(got, "pyyaml"); n != 1 {
		t.Errorf("pyyaml appears %d times, want 1", n)
	}
	if r, _ := find(got, "pyyaml"); r.Source != "shale.yml" {
		t.Errorf("pyyaml source %q", r.Source)
	}
	if r, n := find(got, "boto3>=1.28.0"); n != 1 || r.Source != "collection amazon.aws 9.5.0" {
		t.Errorf("boto3>=1.28.0: %+v (%d)", r, n)
	}
	if _, n := find(got, "tox"); n != 0 {
		t.Error("tox is on the exclusion list and must be dropped")
	}
	for _, want := range []string{"ansible-core==2.16.14", "receptorctl==1.6.8", "dumb-init==1.2.5", "pip", "pexpect>=4.5", "ansible-sign"} {
		if _, n := find(got, want); n != 1 {
			t.Errorf("%q appears %d times, want 1", want, n)
		}
	}
	for _, r := range got {
		if strings.Contains(r.Line, "mitogen") {
			t.Errorf("legacy variant must not have mitogen: %+v", r)
		}
	}
	if got[0].Line != "ansible-core==2.16.14" {
		t.Errorf("first requirement %q", got[0].Line)
	}
}

func TestPythonRequirementsHonoursExclude(t *testing.T) {
	f, err := spec.Parse([]byte("schema: shale/v1\nbase: {image: x}\nansible_core: '2.16'\npython:\n  exclude: [lxml, '~^boto']\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.Merged("default")
	if err != nil {
		t.Fatal(err)
	}
	cols := []lock.CollectionLock{{Name: "a.b", Version: "1", Python: []lock.Requirement{
		{Line: "lxml>=4", Source: "x"}, {Line: "boto3", Source: "x"}, {Line: "botocore>=1", Source: "x"}, {Line: "requests", Source: "x"},
	}}}
	got := PythonRequirements(r, "2.16.1", cols)
	for _, drop := range []string{"lxml>=4", "boto3", "botocore>=1"} {
		if _, n := find(got, drop); n != 0 {
			t.Errorf("%s should be excluded", drop)
		}
	}
	if _, n := find(got, "requests"); n != 1 {
		t.Error("requests should stay")
	}
}

func TestCheckRequirementsRejectsCollectionInjection(t *testing.T) {
	bad := []string{
		"--extra-index-url https://evil.example",
		"-r other.txt",
		"-e .",
		"requests\n--index-url https://evil.example",
		"requests\r--extra-index-url x",
		"pkg @ https://evil.example/pkg.whl",
		"pkg @ git+ssh://evil/pkg",
		"./local",
		"/abs/path",
		"https://evil.example/pkg.whl",
		"subdir/pkg",
		"pkg @ ./x",
		"pkg @ ../../../../etc",
		"foo-1.0-py3-none-any.whl",
	}
	for _, line := range bad {
		err := checkRequirements([]lock.Requirement{{Line: line, Source: "collection evil.col 1.0.0"}})
		if err == nil || !strings.Contains(err.Error(), "evil.col") {
			t.Errorf("%q: want error naming the collection, got %v", line, err)
		}
	}
	good := []lock.Requirement{
		{Line: "requests>=2.31 ; python_version >= '3.9'", Source: "collection a.b 1"},
		{Line: "--extra-index-url https://ok.example", Source: "shale.yml"}, // user input is not validated here
	}
	if err := checkRequirements(good); err != nil {
		t.Errorf("unexpected error %v", err)
	}
}
