package resolve

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func writeTarball(t *testing.T, prefix string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: prefix + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	f.Close()
	return path
}

func checkDeps(t *testing.T, got collectionDeps, err error, py, sys []string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Python, py) || !reflect.DeepEqual(got.System, sys) {
		t.Fatalf("got %+v, want python %v system %v", got, py, sys)
	}
}

func TestCollectionDepsMetaFile(t *testing.T) {
	p := writeTarball(t, "", map[string]string{
		"meta/execution-environment.yml": "version: 1\ndependencies:\n  python: py.txt\n  system: sys.txt\n",
		"py.txt":                         "# comment\nboto3>=1.0  # trailing\n\n-r more.txt\n",
		"more.txt":                       "requests\n",
		"sys.txt":                        "gcc [compile platform:rpm]\n",
		"requirements.txt":               "ignored\n",
		"bindep.txt":                     "ignored\n",
	})
	got, err := readCollectionDeps(p)
	checkDeps(t, got, err, []string{"boto3>=1.0", "requests"}, []string{"gcc [compile platform:rpm]"})
}

func TestCollectionDepsInlineLists(t *testing.T) {
	p := writeTarball(t, "", map[string]string{
		"meta/execution-environment.yaml": "dependencies:\n  python:\n    - foo\n    - bar # c\n  system: [git, \"zip [platform:rpm]\"]\n",
	})
	got, err := readCollectionDeps(p)
	checkDeps(t, got, err, []string{"foo", "bar"}, []string{"git", "zip [platform:rpm]"})
}

func TestCollectionDepsFallbackFiles(t *testing.T) {
	p := writeTarball(t, "", map[string]string{
		"requirements.txt": "pyvmomi\n",
		"bindep.txt":       "   \n",
	})
	got, err := readCollectionDeps(p)
	checkDeps(t, got, err, []string{"pyvmomi"}, nil)
}

func TestCollectionDepsPrefixedTarball(t *testing.T) {
	p := writeTarball(t, "ansible_collections/ns/name/", map[string]string{
		"galaxy.yml":       "namespace: ns\n",
		"requirements.txt": "six\n",
		"bindep.txt":       "libxml2-devel [compile]\n",
	})
	got, err := readCollectionDeps(p)
	checkDeps(t, got, err, []string{"six"}, []string{"libxml2-devel [compile]"})
}

func TestCollectionDepsRejectsAbsoluteAndEscapingPaths(t *testing.T) {
	for _, path := range []string{"/etc/passwd", "../x"} {
		p := writeTarball(t, "", map[string]string{"meta/execution-environment.yml": "dependencies:\n  python: " + path + "\n"})
		if _, err := readCollectionDeps(p); err == nil {
			t.Errorf("expected error for %s", path)
		}
	}
}

func TestCollectionDepsSelfInclude(t *testing.T) {
	p := writeTarball(t, "", map[string]string{
		"requirements.txt": "-r requirements.txt\nsix\n",
	})
	if _, err := readCollectionDeps(p); err == nil {
		t.Fatal("expected error for self-including requirements file")
	}
}

func TestCollectionDepsIncludeFanOutBounded(t *testing.T) {
	files := map[string]string{"requirements.txt": "-r a0.txt\n-r a0.txt\n"}
	// Each file includes the next one twice; without a visited set this is 2^12 expansions.
	name := func(i int) string { return "f" + string(rune('a'+i)) + ".txt" }
	files["requirements.txt"] = "-r " + name(0) + "\n"
	for i := 0; i < 12; i++ {
		files[name(i)] = "pkg" + name(i)[:2] + "\n-r " + name(i+1) + "\n-r " + name(i+1) + "\n"
	}
	files[name(12)] = "leaf\n"
	p := writeTarball(t, "", files)
	done := make(chan struct{})
	var got collectionDeps
	var err error
	go func() { got, err = readCollectionDeps(p); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("fan-out include expansion did not finish")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Python) != 13 {
		t.Fatalf("expected each file expanded once (13 lines), got %d", len(got.Python))
	}
}
