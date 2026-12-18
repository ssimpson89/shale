package containerfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
)

type tmember struct {
	name     string
	body     string
	typeflag byte
	link     string
	mode     int64
}

// buildCollection writes a Galaxy-style tar.gz holding files (name -> body)
// plus extra members added as given. It returns the path and the lock entry.
func buildCollection(t *testing.T, files map[string]string, extra ...tmember) (string, lock.CollectionLock) {
	t.Helper()
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	put := func(m tmember) {
		h := &tar.Header{Name: m.name, Mode: m.mode, Typeflag: m.typeflag, Linkname: m.link}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o600
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(m.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(tmember{name: "MANIFEST.json", body: "{}"})
	for _, n := range names {
		mode := int64(0o600)
		if strings.HasSuffix(n, ".sh") {
			mode = 0o700
		}
		put(tmember{name: n, body: files[n], mode: mode})
	}
	for _, m := range extra {
		put(m)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ns-name-1.0.0.tar.gz")
	if err := os.WriteFile(path, raw.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw.Bytes())
	return path, lock.CollectionLock{Name: "ns.name", Version: "1.0.0", SHA256: hex.EncodeToString(sum[:])}
}

// extract unpacks into a fresh directory and returns it with the error.
func extract(t *testing.T, src string, c lock.CollectionLock, strip []string) (string, error) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "out")
	return dest, extractCollection(src, c, strip, dest)
}

var sampleFiles = map[string]string{
	"README.md":        "hi\n",
	"plugins/a.py":     "print(1)\n",
	"plugins/run.sh":   "#!/bin/sh\n",
	"tests/unit/t.py":  "assert 1\n",
	"meta/runtime.yml": "requires_ansible: '>=2.16'\n",
}

func TestExtractCollection(t *testing.T) {
	src, c := buildCollection(t, sampleFiles, tmember{name: "ansible_collections/ns/name/extra.txt", body: "x"})
	dest, err := extract(t, src, c, []string{"tests"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "plugins", "a.py")); string(b) != "print(1)\n" {
		t.Errorf("plugins/a.py = %q", b)
	}
	if _, err := os.Stat(filepath.Join(dest, "extra.txt")); err != nil {
		t.Errorf("a member under ansible_collections/ns/name/ must land at the root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "tests")); err == nil {
		t.Error("tests survived galaxy.strip")
	}
	for p, exec := range map[string]bool{"plugins/a.py": false, "plugins/run.sh": true} {
		fi, err := os.Stat(filepath.Join(dest, p))
		if err != nil || (fi.Mode().Perm() == 0o755) != exec || (!exec && fi.Mode().Perm() != 0o644) {
			t.Errorf("%s: %v %v", p, fi, err)
		}
	}
}

func TestExtractRejectsWrongTarballHash(t *testing.T) {
	src, c := buildCollection(t, sampleFiles)
	c.SHA256 = strings.Repeat("0", 64)
	dest, err := extract(t, src, c, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		t.Error("output was left behind")
	}
}

func TestExtractRejectsDotDotMember(t *testing.T) {
	for _, name := range []string{"../evil.py", "plugins/../../evil.py", "/etc/passwd", "ansible_collections/other/thing/x.py"} {
		src, c := buildCollection(t, map[string]string{"a": "1"}, tmember{name: name, body: "x"})
		dest, err := extract(t, src, c, nil)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%q: err = %v", name, err)
		}
		if _, statErr := os.Stat(dest); statErr == nil {
			t.Errorf("%q: output was left behind", name)
		}
		if _, statErr := os.Stat(filepath.Join(filepath.Dir(dest), "evil.py")); statErr == nil {
			t.Errorf("%q: wrote outside the destination", name)
		}
	}
}

func TestExtractRejectsHardlink(t *testing.T) {
	src, c := buildCollection(t, map[string]string{"a": "1"}, tmember{name: "plugins/link", typeflag: tar.TypeLink, link: "a"})
	if _, err := extract(t, src, c, nil); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("err = %v", err)
	}
}

// Writing through a symlink that points out of the collection is refused by
// the operating system, whether the link is absolute or relative.
func TestExtractWritesNothingThroughEscapingSymlink(t *testing.T) {
	for _, link := range []string{"../../outside", "../../../outside", "/tmp"} {
		src, c := buildCollection(t, map[string]string{"a": "1"},
			tmember{name: "plugins/link", typeflag: tar.TypeSymlink, link: link},
			tmember{name: "plugins/link/pwned", body: "x"})
		root := t.TempDir()
		dest := filepath.Join(root, "build", "collections", "ns.name")
		os.MkdirAll(filepath.Join(root, "outside"), 0o755)
		if err := extractCollection(src, c, nil, dest); err == nil {
			t.Errorf("%q: extraction through the link succeeded", link)
		}
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if info != nil && filepath.Base(p) == "pwned" {
				t.Errorf("%q: wrote %s", link, p)
			}
			return nil
		})
	}
}

// The reviewer's proof of concept: s points at r inside the collection, and
// L climbs out through s/.., which a lexical check reads as staying inside.
// Case-insensitive file systems add l/x to the mix.
func TestExtractRefusesSymlinkChainEscape(t *testing.T) {
	sym := func(name, link string) tmember { return tmember{name: name, typeflag: tar.TypeSymlink, link: link} }
	src, c := buildCollection(t, map[string]string{"a": "1"},
		tmember{name: "r/", typeflag: tar.TypeDir},
		tmember{name: "a/b/c/d/e/", typeflag: tar.TypeDir},
		sym("a/b/c/d/e/s", "../../../../../r"),
		sym("a/b/c/d/e/L", "s/../../../../outside"),
		tmember{name: "a/b/c/d/e/l/x", body: "owned"})
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "outside"), 0o755)
	dest := filepath.Join(root, "build", "collections", "ns.name")
	extractCollection(src, c, nil, dest)
	entries, _ := os.ReadDir(filepath.Join(root, "outside"))
	if len(entries) != 0 {
		t.Errorf("wrote outside the destination: %v", entries)
	}
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if info != nil && filepath.Base(p) == "x" {
			t.Errorf("wrote %s", p)
		}
		return nil
	})
}

// Real Galaxy tarballs carry relative symlinks inside the collection, for
// example amazon.aws docs/docsite/rst/CHANGELOG.rst -> ../../../CHANGELOG.rst.
func TestExtractKeepsRelativeSymlink(t *testing.T) {
	src, c := buildCollection(t, map[string]string{"CHANGELOG.rst": "log"},
		tmember{name: "docs/docsite/rst/CHANGELOG.rst", typeflag: tar.TypeSymlink, link: "../../../CHANGELOG.rst"})
	dest, err := extract(t, src, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(dest, "docs/docsite/rst/CHANGELOG.rst")); err != nil || got != "../../../CHANGELOG.rst" {
		t.Fatalf("symlink = %q, %v", got, err)
	}
}

func TestExtractSizeCaps(t *testing.T) {
	oldFile, oldTotal := maxFileBytes, maxTotalBytes
	defer func() { maxFileBytes, maxTotalBytes = oldFile, oldTotal }()

	src, c := buildCollection(t, map[string]string{"big": strings.Repeat("x", 4096)})
	maxFileBytes = 1024
	if _, err := extract(t, src, c, nil); err == nil || !strings.Contains(err.Error(), "big") {
		t.Fatalf("per-file cap: err = %v", err)
	}
	maxFileBytes = oldFile
	maxTotalBytes = 2048
	if _, err := extract(t, src, c, nil); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("total cap: err = %v", err)
	}
}

func TestExtractRefusesBadLinkLayouts(t *testing.T) {
	sym := func(name, link string) tmember { return tmember{name: name, typeflag: tar.TypeSymlink, link: link} }
	cases := []struct {
		name  string
		files map[string]string
		extra []tmember
		want  string
	}{
		{"member under a link to a file", map[string]string{"t": "1"}, []tmember{sym("a", "t"), {name: "a/x", body: "2"}}, "member"},
		{"file twice", map[string]string{"t": "1"}, []tmember{{name: "t", body: "2"}}, "exists"},
	}
	for _, tc := range cases {
		src, c := buildCollection(t, tc.files, tc.extra...)
		if _, err := extract(t, src, c, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}
