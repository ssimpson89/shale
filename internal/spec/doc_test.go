package spec

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/aymanbagabas/go-udiff"
	yaml "go.yaml.in/yaml/v4"
)

func ex(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../examples/ascender/shale.yml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type op func(root *yaml.Node) error

func set(value string, path ...string) op {
	return func(r *yaml.Node) error { return Set(r, path, value, false) }
}

func setNull(path ...string) op {
	return func(r *yaml.Node) error { return Set(r, path, "", true) }
}

func appendTo(item string, path ...string) op {
	return func(r *yaml.Node) error { return Append(r, path, item) }
}

func del(path ...string) op {
	return func(r *yaml.Node) error {
		if !Delete(r, path) {
			return fmt.Errorf("no %v", path)
		}
		return nil
	}
}

func removeItem(item string, path ...string) op {
	return func(r *yaml.Node) error {
		if !RemoveItem(r, path, item) {
			return fmt.Errorf("no %s in %v", item, path)
		}
		return nil
	}
}

func edit(t *testing.T, text string, o op) string {
	t.Helper()
	out, err := Edit([]byte(text), o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Root(out); err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, out)
	}
	return string(out)
}

// diffLines returns the lines added and removed between before and after.
func diffLines(before, after string) (added, removed []string) {
	for _, l := range strings.Split(udiff.Unified("a", "b", before, after), "\n") {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return
}

func wantDiff(t *testing.T, before, after string, wantAdded, wantRemoved []string) {
	t.Helper()
	added, removed := diffLines(before, after)
	if strings.Join(added, "\n") != strings.Join(wantAdded, "\n") {
		t.Errorf("added = %q, want %q", added, wantAdded)
	}
	if strings.Join(removed, "\n") != strings.Join(wantRemoved, "\n") {
		t.Errorf("removed = %q, want %q", removed, wantRemoved)
	}
}

func TestEditAddKeepsUntouchedLines(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, set("2.1.0", "variants", "default", "collections", "community.dns"))
	wantDiff(t, orig, got, []string{`      community.dns: "2.1.0"`}, nil)
	lines := strings.Split(got, "\n")
	for i, l := range lines {
		if l == `      community.dns: "2.1.0"` && (lines[i-1] != `      vultr.cloud: "1.14.1"` || lines[i+1] != "") {
			t.Errorf("placed between %q and %q", lines[i-1], lines[i+1])
		}
	}
}

func TestEditAddThenRemoveRestoresBytes(t *testing.T) {
	orig := ex(t)
	for _, c := range []struct {
		add, rm op
	}{
		{set("2.1.0", "variants", "default", "collections", "community.dns"), del("variants", "default", "collections", "community.dns")},
		{set(">=1", "python", "packages", "zzz"), del("python", "packages", "zzz")},
		{appendTo("zsh", "system", "runtime"), removeItem("zsh", "system", "runtime")},
		{appendTo("docs", "galaxy", "strip"), removeItem("docs", "galaxy", "strip")},
	} {
		got := edit(t, edit(t, orig, c.add), c.rm)
		if got != orig {
			a, r := diffLines(orig, got)
			t.Errorf("round trip changed the text: +%q -%q", a, r)
		}
	}
}

func TestEditAppendFlowList(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, appendTo("docs", "galaxy", "strip"))
	wantDiff(t, orig, got, []string{"  strip: [tests, docs]"}, []string{"  strip: [tests]"})
}

func TestEditDeleteWithComment(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, del("python", "packages", "proxmoxer"))
	wantDiff(t, orig, got, nil, []string{`    proxmoxer: ">=2.3"   # 2.2.0 broke proxmox_disk (shipped in image 0.0.7)`})

	got = edit(t, orig, del("variants", "legacy", "system", "crypto_policy"))
	wantDiff(t, orig, got, nil, []string{
		"      # Allows SHA1 so this image can still reach EL7 and EL8 endpoints.",
		"      # Process-wide: it also relaxes TLS to Galaxy and cloud APIs.",
		"      # Never set this on the default variant.",
		"      crypto_policy: DEFAULT:SHA1",
	})

	if _, err := Edit([]byte(orig), del("python", "packages", "nope")); err == nil {
		t.Error("deleting a missing key should report it")
	}
}

func TestEditSetNull(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, setNull("python", "packages", "httpx"))
	wantDiff(t, orig, got, []string{"    httpx:"}, nil)
}

func TestEditRemoveMappingItem(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, removeItem("python3.11-rpm", "variants", "legacy", "system", "runtime"))
	// The list's only item: the key goes too, not "runtime: []".
	wantDiff(t, orig, got, nil, []string{
		"      runtime:",
		"        - name: python3.11-rpm   # EPEL-only on EL9",
		"          repo: epel",
	})
}

func TestEditReplaceScalar(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, set("13.5.0", "variants", "default", "collections", "community.general"))
	wantDiff(t, orig, got, []string{`      community.general: "13.5.0"`}, []string{`      community.general: "13.4.0"`})

	got = edit(t, orig, set(">=2.4", "python", "packages", "proxmoxer"))
	added, _ := diffLines(orig, got)
	if len(added) != 1 || !strings.HasPrefix(added[0], `    proxmoxer: ">=2.4"`) || !strings.HasSuffix(added[0], "# 2.2.0 broke proxmox_disk (shipped in image 0.0.7)") {
		t.Errorf("added %q", added)
	}

	// A null entry gains a value on its own line.
	got = edit(t, orig, set("1.0", "python", "packages", "boto3"))
	added, _ = diffLines(orig, got)
	wantDiff(t, orig, got, []string{`    boto3: "1.0"`}, []string{"    boto3:"})
}

func TestEditCreatesMissingMapsAndLists(t *testing.T) {
	orig := ex(t)
	got := edit(t, orig, set("gcc", "variants", "default", "python", "build_env", "CC"))
	wantDiff(t, orig, got, []string{"      build_env:", "        CC: gcc"}, nil)

	got = edit(t, orig, appendTo("make", "variants", "default", "system", "compile"))
	wantDiff(t, orig, got, []string{"      compile:", "        - make"}, nil)

	got = edit(t, orig, appendTo("zsh", "system", "runtime"))
	wantDiff(t, orig, got, []string{"    - zsh"}, nil)
	if !strings.Contains(got, "    - zsh\n  compile:") {
		t.Error("zsh not appended after the last runtime item")
	}
}

func TestEditRemoveScalarItems(t *testing.T) {
	orig := ex(t)
	// The last item takes its key with it, and so the emptied galaxy: too.
	got := edit(t, orig, removeItem("tests", "galaxy", "strip"))
	wantDiff(t, orig, got, nil, []string{"galaxy:", "  # Collections' own test suites are never loaded by a job.", "  strip: [tests]"})

	got = edit(t, orig, removeItem("sudo", "system", "runtime"))
	wantDiff(t, orig, got, nil, []string{"    - sudo"})
}

func TestEditNewTopLevelKeyGoesAboveVariants(t *testing.T) {
	src := "schema: shale/v1\nbase: {image: x}\n\n# the variants\nvariants:\n  a: {}\n"
	got := edit(t, src, set("1.0.0", "collections", "a.b"))
	want := "schema: shale/v1\nbase: {image: x}\ncollections:\n  a.b: 1.0.0\n\n# the variants\nvariants:\n  a: {}\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	got = edit(t, src, appendTo("git", "system", "runtime"))
	if !strings.Contains(got, "system:\n  runtime:\n    - git\n\n# the variants\nvariants:") {
		t.Errorf("got\n%s", got)
	}
}

func TestEditDeleteNeverRemovesAVariant(t *testing.T) {
	src := "schema: shale/v1\nvariants:\n  a:\n    python:\n      packages:\n        boto3:\n"
	got := edit(t, src, del("variants", "a", "python", "packages", "boto3"))
	if got != "schema: shale/v1\nvariants:\n  a: {}\n" && got != "schema: shale/v1\nvariants:\n  a:\n" {
		t.Errorf("got\n%s", got)
	}
}

func TestEditFlowLists(t *testing.T) {
	src := "schema: shale/v1\nimage: x\nplatforms: [linux/amd64, linux/arm64]\n"
	got := edit(t, src, removeItem("linux/amd64", "platforms"))
	if got != "schema: shale/v1\nimage: x\nplatforms: [linux/arm64]\n" {
		t.Errorf("got %q", got)
	}
	got = edit(t, got, appendTo("linux/amd64", "platforms"))
	if got != "schema: shale/v1\nimage: x\nplatforms: [linux/arm64, linux/amd64]\n" {
		t.Errorf("got %q", got)
	}

	src = "schema: shale/v1\nvariants:\n  a:\n    remove: {collections: [x]}\n"
	got = edit(t, src, appendTo("y", "variants", "a", "remove", "collections"))
	if got != "schema: shale/v1\nvariants:\n  a:\n    remove: {collections: [x, y]}\n" {
		t.Errorf("got %q", got)
	}
	got = edit(t, src, appendTo("y", "variants", "a", "remove", "runtime"))
	if got != "schema: shale/v1\nvariants:\n  a:\n    remove: {collections: [x], runtime: [y]}\n" {
		t.Errorf("got %q", got)
	}
}

func TestEditEmptyCollections(t *testing.T) {
	// What shale init writes.
	src := "schema: shale/v1\nimage: x\ncollections: {}\n  # community.general: \"13.4.0\"\n  # ansible.posix: \"2.2.2\"\n  # (add with: shale add <collection>)\n"
	got := edit(t, src, set("2.0.0", "collections", "ansible.posix"))
	if !strings.HasPrefix(got, "schema: shale/v1\nimage: x\ncollections:\n  ansible.posix: 2.0.0\n") || strings.Count(got, "#") != 3 {
		t.Errorf("got:\n%s", got)
	}
	if _, err := Root([]byte(got)); err != nil {
		t.Error(err)
	}
}

func TestEditEmptyUnderVariant(t *testing.T) {
	src := "schema: shale/v1\nvariants:\n  a:\n    collections: {}\n    system:\n      runtime: []\n  b: {}\n"
	got := edit(t, src, set("1.0.0", "variants", "a", "collections", "x.y"))
	want := "schema: shale/v1\nvariants:\n  a:\n    collections:\n      x.y: 1.0.0\n    system:\n      runtime: []\n  b: {}\n"
	if got != want {
		t.Errorf("got %q", got)
	}
	got = edit(t, src, appendTo("git", "variants", "a", "system", "runtime"))
	if want := "schema: shale/v1\nvariants:\n  a:\n    collections: {}\n    system:\n      runtime: [git]\n  b: {}\n"; got != want {
		t.Errorf("got %q", got)
	}
	got = edit(t, src, set("1.0.0", "variants", "b", "collections", "x.y"))
	if want := "schema: shale/v1\nvariants:\n  a:\n    collections: {}\n    system:\n      runtime: []\n  b:\n    collections:\n      x.y: 1.0.0\n"; got != want {
		t.Errorf("got %q", got)
	}
}

func TestEditNoTrailingNewline(t *testing.T) {
	got := edit(t, "schema: shale/v1\nimage: x", set("1", "env", "FORCE"))
	if got != "schema: shale/v1\nimage: x\nenv:\n  FORCE: \"1\"" {
		t.Errorf("got %q", got)
	}
}

func TestEditErrors(t *testing.T) {
	orig := ex(t)
	for _, o := range []op{
		set("x", "image", "sub"),
		set("x", "python"),
		appendTo("x", "image"),
	} {
		if _, err := Edit([]byte(orig), o); err == nil {
			t.Error("expected an error")
		}
	}
	if _, err := Edit([]byte("- a\n"), func(*yaml.Node) error { return nil }); err == nil {
		t.Error("a top-level list should be rejected")
	}
}

func TestEditQuoting(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain", "plain"},
		{"a:b", "a:b"},
		{">=1.0", `">=1.0"`},
		{"true", `"true"`},
		{"12", `"12"`},
		{" lead", `" lead"`},
	} {
		got := edit(t, "a: 1\n", set(tc.in, "k"))
		want := "a: 1\nk: " + tc.want + "\n"
		if got != want {
			t.Errorf("%q: got %q, want %q", tc.in, got, want)
		}
	}
}

func TestEditDeleteCommentBoundaries(t *testing.T) {
	src := "schema: shale/v1\nimage: x\npython:\n  packages:\n    b: 2\n      # about b\n    # about c\n    c: 3\n    # about d\n    d: 4\n"
	got := edit(t, src, del("python", "packages", "c"))
	// The parser attaches both comment lines to c, so both go with it.
	want := "schema: shale/v1\nimage: x\npython:\n  packages:\n    b: 2\n    # about d\n    d: 4\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// ---- layouts the encoder rewrites ----

// plain is the text parsed to plain Go values.
func plain(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("does not parse: %v\n%s", err, text)
	}
	return v
}

// editOrRefuse applies o and, unless the editor refused, checks the result
// holds exactly the values of want. Refusing is allowed; corrupting is not.
func editOrRefuse(t *testing.T, text, want string, o op) string {
	t.Helper()
	out, err := Edit([]byte(text), o)
	if err != nil {
		if err.Error() != errLayout.Error() {
			t.Fatalf("unexpected error: %v", err)
		}
		return ""
	}
	if !reflect.DeepEqual(plain(t, string(out)), plain(t, want)) {
		t.Fatalf("result differs from the wanted values:\n%s", out)
	}
	return string(out)
}

const alignedList = "system:\n  runtime:\n    - subversion  # svn\n    - sudo        # become\n    - terraform   # from the hashicorp repo\n"

func TestEditAlignedCommentsRemove(t *testing.T) {
	got := edit(t, alignedList, removeItem("terraform", "system", "runtime"))
	want := "system:\n  runtime:\n    - subversion  # svn\n    - sudo        # become\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	got = edit(t, alignedList, removeItem("sudo", "system", "runtime"))
	want = "system:\n  runtime:\n    - subversion  # svn\n    - terraform   # from the hashicorp repo\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEditAlignedCommentsAppend(t *testing.T) {
	got := edit(t, alignedList, appendTo("zip", "system", "runtime"))
	if !strings.HasPrefix(got, alignedList) || !strings.HasSuffix(got, "    - zip\n") {
		t.Errorf("got\n%s", got)
	}
}

func TestEditAlignedCommentsSet(t *testing.T) {
	in := "python:\n  packages:\n    boto3:     \">=1\"   # aws\n    requests:  \">=2\"   # http\n    urllib3:   \">=1\"   # net\n"
	got := edit(t, in, set(">=3", "python", "packages", "urllib3"))
	if !strings.Contains(got, "boto3:     \">=1\"   # aws\n") || !strings.Contains(got, "requests:  \">=2\"   # http\n") || !strings.Contains(got, ">=3") {
		t.Errorf("got\n%s", got)
	}
	got = edit(t, in, del("python", "packages", "requests"))
	if want := "python:\n  packages:\n    boto3:     \">=1\"   # aws\n    urllib3:   \">=1\"   # net\n"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEditExtraSpacesAfterColon(t *testing.T) {
	in := "python:\n  packages:\n    boto3:   \">=1\"\n    requests:   \">=2\"\n"
	got := edit(t, in, del("python", "packages", "requests"))
	if want := "python:\n  packages:\n    boto3:   \">=1\"\n"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestEditCRLF(t *testing.T) {
	in := "system:\r\n  runtime:\r\n    - git\r\n    - rsync\r\n"
	got := edit(t, in, appendTo("zip", "system", "runtime"))
	if want := in + "    - zip\r\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	got = edit(t, in, removeItem("git", "system", "runtime"))
	if want := "system:\r\n  runtime:\r\n    - rsync\r\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestEditCompactSequence(t *testing.T) {
	in := "system:\n  runtime:\n  - git\n  - rsync\n"
	editOrRefuse(t, in, "system:\n  runtime:\n  - git\n  - rsync\n  - zip\n", appendTo("zip", "system", "runtime"))
	editOrRefuse(t, in, "system:\n  runtime:\n  - rsync\n", removeItem("git", "system", "runtime"))
}

func TestEditFourSpaceIndent(t *testing.T) {
	in := "system:\n    runtime:\n        - git\n        - rsync\npython:\n    packages:\n        boto3: \">=1\"\n"
	editOrRefuse(t, in, "system:\n  runtime: [git, rsync, zip]\npython:\n  packages:\n    boto3: \">=1\"\n", appendTo("zip", "system", "runtime"))
	editOrRefuse(t, in, "system:\n  runtime: [rsync]\npython:\n  packages:\n    boto3: \">=1\"\n", removeItem("git", "system", "runtime"))
	editOrRefuse(t, in, "system:\n  runtime: [git, rsync]\npython:\n  packages:\n    boto3: \">=2\"\n", set(">=2", "python", "packages", "boto3"))
}

func TestEditCommentOnParentAndItem(t *testing.T) {
	in := "system:\n  runtime:  # the runtime set\n    - git  # vcs\n    - rsync  # copy\n"
	editOrRefuse(t, in, "system:\n  runtime: [git]\n", removeItem("rsync", "system", "runtime"))
	editOrRefuse(t, in, "system:\n  runtime: [git, rsync, zip]\n", appendTo("zip", "system", "runtime"))
}

func TestEditThatChangesNothingIsAnError(t *testing.T) {
	if _, err := Edit([]byte(ex(t)), func(*yaml.Node) error { return nil }); err == nil {
		t.Error("an edit that changed nothing should be an error")
	}
}
