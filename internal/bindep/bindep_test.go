package bindep

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const rocky10 = "NAME=\"Rocky Linux\"\nVERSION=\"10.1 (Red Quartz)\"\nID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\nVERSION_ID=\"10.1\"\n"
const rocky9 = "NAME=\"Rocky Linux\"\nVERSION=\"9.6 (Blue Onyx)\"\nID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\nVERSION_ID=\"9.6\"\n"

func lines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/bindep/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func parseInput(t *testing.T) []Entry {
	t.Helper()
	b, err := os.ReadFile("../../testdata/bindep/rocky10-input.txt")
	if err != nil {
		t.Fatal(err)
	}
	e, err := Parse(string(b), "test")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func minus(a, b []string) []string {
	skip := map[string]bool{}
	for _, x := range b {
		skip[x] = true
	}
	var out []string
	for _, x := range a {
		if !skip[x] {
			out = append(out, x)
		}
	}
	return out
}

func TestRocky10Golden(t *testing.T) {
	entries := parseInput(t)
	plat := Platform(ParseOSRelease([]byte(rocky10)))
	runtime := Select(entries, plat, nil)
	if want := lines(t, "rocky10-runtime.txt"); !reflect.DeepEqual(runtime, want) {
		t.Fatalf("runtime = %v, want %v", runtime, want)
	}
	compile := Select(entries, plat, []string{"compile"})
	if got, want := minus(compile, runtime), lines(t, "rocky10-compile-only.txt"); !reflect.DeepEqual(got, want) {
		t.Fatalf("compile-only = %v, want %v", got, want)
	}
}

func TestRocky9Excludes(t *testing.T) {
	entries := parseInput(t)
	plat := Platform(ParseOSRelease([]byte(rocky9)))
	// depends.py platform_profiles (lines 348-351, 430-440) emits only the
	// distro id (rocky), its release bits (rocky-9, rocky-9.6), codename bits,
	// base-py3, redhat and rpm for ID=rocky. It never adds rhel or centos
	// atoms, so "platform:rhel-9" and "platform:centos-9" do not match and
	// python3-devel [compile platform:centos-9 platform:rhel-9] is excluded.
	for _, profiles := range [][]string{nil, {"compile"}} {
		for _, n := range Select(entries, plat, profiles) {
			if n == "python3-devel" {
				t.Fatalf("python3-devel selected with profiles %v on rocky 9", profiles)
			}
		}
	}
	for _, want := range []string{"platform:rocky", "platform:rocky-9", "platform:rocky-9.6", "platform:base-py3", "platform:redhat", "platform:rpm"} {
		if !contains(plat, want) {
			t.Errorf("platform %v missing %s", plat, want)
		}
	}
	if contains(plat, "platform:rhel") || contains(plat, "platform:rhel-9") {
		t.Errorf("platform %v must not include rhel atoms", plat)
	}
	if !sort.StringsAreSorted(plat) {
		t.Errorf("platform not sorted: %v", plat)
	}
}

func TestPlatformRocky10(t *testing.T) {
	got := Platform(ParseOSRelease([]byte(rocky10)))
	want := []string{"platform:base-py3", "platform:redhat", "platform:rocky", "platform:rocky-10", "platform:rocky-10.1", "platform:rocky-red", "platform:rocky-red-quartz", "platform:rpm"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSelectSemantics(t *testing.T) {
	plat := []string{"platform:rpm", "platform:redhat", "platform:base-py3"}
	cases := []struct {
		name     string
		line     string
		profiles []string
		want     bool
	}{
		{"bare", "a1", nil, true},
		{"platform match", "a1 [platform:rpm]", nil, true},
		{"platform miss", "a1 [platform:dpkg]", nil, false},
		{"negated platform hit", "a1 [!platform:rpm]", nil, false},
		{"negated platform miss", "a1 [!platform:dpkg]", nil, true},
		{"user profile not requested", "a1 [test]", nil, false},
		{"user profile requested", "a1 [test]", []string{"test"}, true},
		{"default profile entry", "a1 [default]", nil, true},
		{"default dropped when profile named", "a1 [default]", []string{"test"}, false},
		{"negated user profile", "a1 [!test]", []string{"test"}, false},
		{"group both hold", "a1 [(platform:redhat platform:base-py3)]", nil, true},
		{"group one fails", "a1 [(platform:redhat platform:dpkg)]", nil, false},
		{"group negation", "a1 [(platform:redhat !platform:dpkg)]", nil, true},
		{"platform and user both", "a1 [platform:rpm test]", nil, false},
		{"platform and user both requested", "a1 [platform:rpm test]", []string{"test"}, true},
		{"version ignored", "a1 [platform:rpm] >=1.0,<2", nil, true},
		{"trailing comment", "a1 [platform:rpm] # note", nil, true},
	}
	for _, c := range cases {
		e, err := Parse(c.line+"\n", "t")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := len(Select(e, plat, c.profiles)) == 1
		if got != c.want {
			t.Errorf("%s: %q profiles %v = %v, want %v", c.name, c.line, c.profiles, got, c.want)
		}
	}
}

func TestParseIgnoresCommentsAndBlanks(t *testing.T) {
	e, err := Parse("# top\n\n  \nfoo [platform:rpm]  # from collection x\nbar\n", "src")
	if err != nil {
		t.Fatal(err)
	}
	if len(e) != 2 || e[0].Name != "foo" || e[1].Name != "bar" || e[0].Source != "src" {
		t.Fatalf("got %+v", e)
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{"foo [platform:rpm\n", "foo [Bad]\n", "foo bar\n", "foo [(a b]\n"} {
		if _, err := Parse(bad, "s"); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
