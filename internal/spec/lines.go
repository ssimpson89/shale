package spec

import (
	"fmt"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// ValidationError is the findings that make a shale.yml invalid, each with the
// line it was found on (0 when unknown).
type ValidationError struct{ Findings []Finding }

// Error is one line for one problem; for more, a count and then one indented
// line per problem.
func (e *ValidationError) Error() string {
	var lines []string
	for _, f := range e.Findings {
		prefix := "shale.yml"
		if f.Line > 0 {
			prefix += ":" + strconv.Itoa(f.Line)
		}
		lines = append(lines, fmt.Sprintf("%s: %s: %s", prefix, f.Path, f.Message))
	}
	if len(lines) == 1 {
		return lines[0]
	}
	return fmt.Sprintf("shale.yml has %d problems:\n  %s", len(lines), strings.Join(lines, "\n  "))
}

// WithLines fills in Line for each finding from the shale.yml text in data. A
// path that is not in the file (a missing required key) gets the line of its
// nearest ancestor that is.
func WithLines(data []byte, fs []Finding) []Finding {
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 {
		return fs
	}
	for i := range fs {
		fs[i].Line = lineOf(doc.Content[0], fs[i].Path)
	}
	return fs
}

// lineOf follows a finding path such as "variants.legacy.collections.a.b" or
// "steps[0].at" through n. Mapping keys may contain dots (collection names),
// so each step tries every key the rest of the path starts with.
func lineOf(n *yaml.Node, path string) int {
	line := n.Line
	for path != "" {
		next, rest := (*yaml.Node)(nil), ""
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				if r, ok := cutKey(path, k); ok && (next == nil || len(r) < len(rest)) {
					next, rest = n.Content[i+1], r
					line = n.Content[i].Line
				}
			}
		case yaml.SequenceNode:
			if r, ok := strings.CutPrefix(path, "["); ok {
				num, r, _ := strings.Cut(r, "]")
				if i, err := strconv.Atoi(num); err == nil && i < len(n.Content) {
					next, rest = n.Content[i], strings.TrimPrefix(r, ".")
					line = next.Line
				}
			}
		}
		if next == nil {
			return line
		}
		n, path = next, rest
	}
	return line
}

// cutKey reports whether path starts with the mapping key k, and what is left.
func cutKey(path, k string) (string, bool) {
	r, ok := strings.CutPrefix(path, k)
	switch {
	case !ok:
		return "", false
	case r == "":
		return "", true
	case r[0] == '.':
		return r[1:], true
	case r[0] == '[':
		return r, true
	}
	return "", false
}
