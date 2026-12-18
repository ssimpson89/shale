package resolve

// This file reads a collection's Python and system dependency lists, from
// the same files ansible-builder reads (meta/execution-environment.yml,
// requirements.txt, bindep.txt). Tarballs come from Galaxy
// servers and are untrusted: members are read up to maxFile bytes, paths may
// not leave the collection, and -r includes are bounded.

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// collectionDeps holds a collection's dependency lines with comments and
// blank lines removed.
type collectionDeps struct{ Python, System []string }

// maxFile bounds how much of one archive member is read.
const maxFile = 8 << 20

// commentRE is ansible-builder's COMMENT_RE: a comment at the start of a line
// or after whitespace.
var commentRE = regexp.MustCompile(`(?:^|\s+)#.*$`)

// readCollectionDeps reads the dependency lists of a Galaxy collection
// artifact (.tar.gz).
func readCollectionDeps(p string) (collectionDeps, error) {
	t, err := openTarball(p)
	if err != nil {
		return collectionDeps{}, err
	}
	pyRef, sysRef, err := references(t)
	if err != nil {
		return collectionDeps{}, err
	}
	var d collectionDeps
	if d.Python, err = pyLines(t, pyRef, &incState{stack: map[string]bool{}, done: map[string]bool{}}, 0); err != nil {
		return collectionDeps{}, err
	}
	if d.System, err = sysLines(t, sysRef); err != nil {
		return collectionDeps{}, err
	}
	return d, nil
}

// manifestDependencies returns the collection dependencies MANIFEST.json
// declares, the map Galaxy serves as the version's metadata.dependencies.
func manifestDependencies(p string) (map[string]string, error) {
	t, err := openTarball(p)
	if err != nil {
		return nil, err
	}
	b, ok, err := t.read("MANIFEST.json")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s: no MANIFEST.json", p)
	}
	var m struct {
		CollectionInfo struct {
			Dependencies map[string]string `json:"dependencies"`
		} `json:"collection_info"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: MANIFEST.json: %w", p, err)
	}
	return m.CollectionInfo.Dependencies, nil
}

// usualMembers are the files nearly every dependency lookup needs. One pass
// over the archive keeps them; a file named only by
// meta/execution-environment.yml or a -r include costs another pass.
var usualMembers = []string{"MANIFEST.json", "meta/execution-environment.yml", "meta/execution-environment.yaml", "requirements.txt", "bindep.txt"}

// artifactFile is a collection artifact. Members sit either at the archive root
// or under ansible_collections/<ns>/<name>/ (prefix).
type artifactFile struct {
	path, prefix string
	usual        map[string][]byte // by member name
}

func openTarball(p string) (*artifactFile, error) {
	t := &artifactFile{path: p, usual: map[string][]byte{}}
	err := walk(p, func(name string, r io.Reader) (bool, error) {
		rel := name
		if parts := strings.SplitN(name, "/", 4); len(parts) == 4 && parts[0] == "ansible_collections" {
			if t.prefix == "" {
				t.prefix = strings.Join(parts[:3], "/") + "/"
			}
			rel = parts[3]
		}
		if slices.Contains(usualMembers, rel) {
			b, err := io.ReadAll(io.LimitReader(r, maxFile))
			if err != nil {
				return true, err
			}
			t.usual[name] = b
		}
		return false, nil
	})
	return t, err
}

// read returns the member at rel (relative to the collection root) and
// whether it exists.
func (t *artifactFile) read(rel string) ([]byte, bool, error) {
	want := t.prefix + rel
	if slices.Contains(usualMembers, rel) {
		b, ok := t.usual[want]
		return b, ok, nil
	}
	var data []byte
	found := false
	err := walk(t.path, func(name string, r io.Reader) (bool, error) {
		if name != want {
			return false, nil
		}
		b, err := io.ReadAll(io.LimitReader(r, maxFile))
		data, found = b, err == nil
		return true, err
	})
	return data, found, err
}

func cleanMember(name string) string {
	return strings.TrimPrefix(path.Clean(strings.ReplaceAll(name, "\\", "/")), "./")
}

// walk calls fn for each regular file in the tarball.
func walk(p string, fn func(name string, r io.Reader) (stop bool, err error)) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		stop, err := fn(cleanMember(h.Name), tr)
		if err != nil || stop {
			return err
		}
	}
}

// ref is a dependency entry: a file path relative to the collection root, or
// an inline list.
type ref struct {
	file   string
	inline []string
}

func (r ref) empty() bool { return r.file == "" && r.inline == nil }

type metaFile struct {
	Dependencies struct {
		Python any `yaml:"python"`
		System any `yaml:"system"`
	} `yaml:"dependencies"`
}

// references mirrors CollectionDefinition.__init__: meta/execution-environment
// (.yml before .yaml) wins; without it, root requirements.txt and bindep.txt
// are used when they have non-blank content.
func references(src *artifactFile) (py, sys ref, err error) {
	for _, ext := range []string{"yml", "yaml"} {
		rel := "meta/execution-environment." + ext
		b, ok, err := src.read(rel)
		if err != nil {
			return py, sys, err
		}
		if !ok {
			continue
		}
		var m metaFile
		if err := yaml.Unmarshal(b, &m); err != nil {
			return py, sys, fmt.Errorf("%s: %w", rel, err)
		}
		if py, err = toRef(m.Dependencies.Python, rel, "python"); err != nil {
			return py, sys, err
		}
		if sys, err = toRef(m.Dependencies.System, rel, "system"); err != nil {
			return py, sys, err
		}
		return py, sys, nil
	}
	for _, c := range []struct {
		file string
		dst  *ref
	}{{"requirements.txt", &py}, {"bindep.txt", &sys}} {
		b, ok, err := src.read(c.file)
		if err != nil {
			return py, sys, err
		}
		if ok && strings.TrimSpace(string(b)) != "" {
			*c.dst = ref{file: c.file}
		}
	}
	return py, sys, nil
}

func toRef(v any, where, key string) (ref, error) {
	switch x := v.(type) {
	case nil:
		return ref{}, nil
	case string:
		return ref{file: x}, nil
	case []any:
		var l []string
		for _, i := range x {
			s, ok := i.(string)
			if !ok {
				return ref{}, fmt.Errorf("%s: dependencies.%s entries must be strings", where, key)
			}
			l = append(l, s)
		}
		return ref{inline: l}, nil
	}
	return ref{}, fmt.Errorf("%s: dependencies.%s must be a file path or a list", where, key)
}

// cleanRel validates a collection-relative path the way ansible-builder does
// (absolute paths are an error) and additionally rejects paths that leave the
// collection root.
func cleanRel(p string) (string, error) {
	if path.IsAbs(p) || filepath.IsAbs(p) {
		return "", fmt.Errorf("collections must specify relative paths for requirements files, got %q", p)
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("requirements path %q is outside the collection", p)
	}
	return c, nil
}

func readRel(src *artifactFile, p string) ([]byte, error) {
	rel, err := cleanRel(p)
	if err != nil {
		return nil, err
	}
	b, ok, err := src.read(rel)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("expected requirements file not present: %s", rel)
	}
	return b, nil
}

// strip applies line_is_empty and strip_comments: drop blank and "#" lines and
// trailing comments.
func strip(line string) string {
	return commentRE.ReplaceAllString(strings.TrimSpace(line), "")
}

const maxIncludeDepth = 16

// incState bounds "-r" expansion of untrusted input: a file on the current
// include stack is a cycle (error), and a file already expanded is skipped, so
// each member is read at most once however the includes fan out.
type incState struct{ stack, done map[string]bool }

// pyLines mirrors pip_file_data, following "-r"/"--requirement" includes
// relative to the including file.
func pyLines(src *artifactFile, r ref, st *incState, depth int) ([]string, error) {
	if r.empty() {
		return nil, nil
	}
	if r.inline != nil {
		return stripAll(r.inline), nil
	}
	if depth > maxIncludeDepth {
		return nil, fmt.Errorf("requirements includes nested deeper than %d (%s)", maxIncludeDepth, r.file)
	}
	key := path.Clean(r.file)
	if st.stack[key] {
		return nil, fmt.Errorf("requirements file %s includes itself", key)
	}
	if st.done[key] {
		return nil, nil
	}
	st.stack[key], st.done[key] = true, true
	defer delete(st.stack, key)
	b, err := readRel(src, r.file)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, raw := range strings.Split(string(b), "\n") {
		line := strip(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "-r") || strings.HasPrefix(line, "--requirement") {
			f := strings.Fields(line)
			if len(f) < 2 {
				return nil, fmt.Errorf("%s: %q needs a file name", r.file, line)
			}
			sub, err := pyLines(src, ref{file: path.Join(path.Dir(r.file), f[1])}, st, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
			continue
		}
		out = append(out, line)
	}
	return out, nil
}

func sysLines(src *artifactFile, r ref) ([]string, error) {
	if r.empty() {
		return nil, nil
	}
	if r.inline != nil {
		return stripAll(r.inline), nil
	}
	b, err := readRel(src, r.file)
	if err != nil {
		return nil, err
	}
	return stripAll(strings.Split(string(b), "\n")), nil
}

func stripAll(lines []string) []string {
	var out []string
	for _, l := range lines {
		if s := strip(l); s != "" {
			out = append(out, s)
		}
	}
	return out
}
