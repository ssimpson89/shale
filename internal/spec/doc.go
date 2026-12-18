package spec

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/aymanbagabas/go-udiff"
	yaml "go.yaml.in/yaml/v4"
)

// The editor changes shale.yml text without re-encoding it. The text is parsed
// twice; the second tree is edited; both are dumped the same way (R0 and R1).
// The diff R0 to R1 is exactly the edit, in the encoder's layout. The diff
// orig to R0 says where each encoder line sits in the original, so the edit
// is moved onto the original text, and everything the edit did not touch
// (comments, blank lines, quoting, indentation) stays byte for byte.

func dump(n *yaml.Node) string {
	out, err := yaml.Dump(n, yaml.WithIndent(2), yaml.WithCompactSeqIndent(false), yaml.WithLineWidth(-1), yaml.WithQuotePreference(yaml.QuoteLegacy))
	if err != nil {
		return ""
	}
	return string(out)
}

// Root parses text and returns its top-level mapping.
func Root(text []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("top level must be a mapping")
	}
	return doc.Content[0], nil
}

// Edit applies fn to the top-level mapping of text and returns the new text.
// If fn fails, so does Edit. So does an edit that changes nothing, and an edit
// whose result does not hold exactly the values of the edited tree (nothing is
// ever returned that would write the wrong thing).
func Edit(text []byte, fn func(root *yaml.Node) error) ([]byte, error) {
	if _, err := Root(text); err != nil {
		return nil, err
	}
	crlf := bytes.Contains(text, []byte("\r\n"))
	if crlf {
		text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	}
	orig := string(text)
	bare := !strings.HasSuffix(orig, "\n") // the encoder always ends with a newline
	if bare {
		orig += "\n"
	}
	var n0, n1 yaml.Node
	if err := yaml.Unmarshal(text, &n0); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(text, &n1); err != nil {
		return nil, err
	}
	if err := fn(n1.Content[0]); err != nil {
		return nil, err
	}
	r0 := dump(&n0)
	toR0 := perLine(orig, udiff.Lines(orig, r0))
	// pos maps an offset in r0 to the original. An offset inside a line the
	// encoder rewrote maps to the start of that rewrite.
	pos := func(p int, end bool) int {
		delta := 0
		for _, e := range toR0 {
			ns := e.Start + delta
			if p < ns || (end && p == ns) {
				break
			}
			if p < ns+len(e.New) {
				return e.Start
			}
			delta += len(e.New) - (e.End - e.Start)
		}
		return p - delta
	}
	var edits []udiff.Edit
	for _, e := range udiff.Lines(r0, dump(&n1)) {
		start := pos(e.Start, e.Start == e.End) // a pure insert goes before a rewritten line
		edits = append(edits, udiff.Edit{Start: start, End: max(start, pos(e.End, true)), New: e.New})
	}
	out, err := udiff.Apply(orig, edits)
	if err != nil {
		return nil, err
	}
	var want, got any
	if err := n1.Decode(&want); err != nil {
		return nil, err
	}
	if yaml.Unmarshal([]byte(out), &got) != nil || !reflect.DeepEqual(want, got) {
		return nil, errLayout
	}
	if bare {
		out = strings.TrimSuffix(out, "\n")
	}
	if out == string(text) {
		return nil, errors.New("that edit changes nothing in shale.yml")
	}
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return []byte(out), nil
}

// perLine splits an edit that rewrites k lines as k lines into k edits, so an
// offset in one rewritten line cannot be mistaken for another.
func perLine(orig string, edits []udiff.Edit) []udiff.Edit {
	lines := func(s string) []string {
		l := strings.SplitAfter(s, "\n")
		return l[:len(l)-1+min(1, len(l[len(l)-1]))]
	}
	var out []udiff.Edit
	for _, e := range edits {
		old, add := lines(orig[e.Start:e.End]), lines(e.New)
		if len(old) != len(add) || len(old) < 2 {
			out = append(out, e)
			continue
		}
		at := e.Start
		for i := range old {
			out = append(out, udiff.Edit{Start: at, End: at + len(old[i]), New: add[i]})
			at += len(old[i])
		}
	}
	return out
}

// ---- operations on a tree from Edit (or Root) ----

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null" && n.Value == ""
}

func mapIndex(m *yaml.Node, key string) int {
	if m.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return i
			}
		}
	}
	return -1
}

// Lookup follows path through mappings and returns the node there, or nil.
func Lookup(n *yaml.Node, path []string) *yaml.Node {
	for _, seg := range path {
		i := mapIndex(n, seg)
		if i < 0 {
			return nil
		}
		n = n.Content[i+1]
	}
	return n
}

// HasItem reports whether the list seq holds name, as a scalar item or as a
// mapping item whose "name" is name.
func HasItem(seq *yaml.Node, name string) bool { return itemIndex(seq, name) >= 0 }

func itemIndex(seq *yaml.Node, name string) int {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return -1
	}
	for i, it := range seq.Content {
		if it.Kind == yaml.ScalarNode && it.Value == name {
			return i
		}
		if j := mapIndex(it, "name"); j >= 0 && it.Content[j+1].Value == name {
			return i
		}
	}
	return -1
}

func str(v string, style yaml.Style) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: style}
}

// value is a new scalar written in style; with none given, plain if it can
// be, else double-quoted (the encoder alone would pick single quotes).
func value(v string, style yaml.Style) *yaml.Node {
	n := str(v, style)
	if style == 0 && (strings.HasPrefix(dump(n), "'") || strings.HasPrefix(dump(n), `"`)) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// quoteStyle is the quoting every scalar in nodes shares (0 if they differ or
// there are none), so a new value is written like its neighbours.
func quoteStyle(nodes []*yaml.Node) yaml.Style {
	var st yaml.Style
	n := 0
	for _, v := range nodes {
		if v.Kind != yaml.ScalarNode || v.Tag == "!!null" {
			continue
		}
		q := v.Style & (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle)
		if n > 0 && q != st {
			return 0
		}
		st, n = q, n+1
	}
	return st
}

// open makes n a block mapping (or sequence) if it is an empty value or an
// empty flow collection, and errors if it is something else.
func open(n *yaml.Node, kind yaml.Kind, what string) error {
	switch {
	case isNull(n):
		n.Kind, n.Tag, n.Style = kind, map[yaml.Kind]string{yaml.MappingNode: "!!map", yaml.SequenceNode: "!!seq"}[kind], 0
	case n.Kind != kind:
		return fmt.Errorf("%s is not a %s", what, map[yaml.Kind]string{yaml.MappingNode: "mapping", yaml.SequenceNode: "list"}[kind])
	case len(n.Content) == 0 && kind == yaml.MappingNode:
		n.Style &^= yaml.FlowStyle
	}
	return nil
}

// addKey adds key: v to the mapping m and returns its index. A new top-level
// key goes above variants:, so it reads as part of the shared section.
func addKey(m *yaml.Node, key string, v *yaml.Node, top bool) int {
	at := len(m.Content)
	if j := mapIndex(m, "variants"); top && j >= 0 {
		at = j
	}
	m.Content = slices.Insert(m.Content, at, str(key, 0), v)
	return at
}

// Set sets the scalar at path, creating missing mappings. With null the value
// is left empty ("key:"). It will not replace a mapping or a list.
func Set(root *yaml.Node, path []string, val string, null bool) error {
	cur := root
	for i, seg := range path[:len(path)-1] {
		if err := open(cur, yaml.MappingNode, dotted(path[:i])); err != nil {
			return err
		}
		j := mapIndex(cur, seg)
		if j < 0 {
			j = addKey(cur, seg, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, i == 0)
		}
		cur = cur.Content[j+1]
	}
	last := path[len(path)-1]
	if err := open(cur, yaml.MappingNode, dotted(path[:len(path)-1])); err != nil {
		return err
	}
	var siblings []*yaml.Node
	for i := 0; i+1 < len(cur.Content); i += 2 {
		if cur.Content[i].Value != last {
			siblings = append(siblings, cur.Content[i+1])
		}
	}
	v := value(val, quoteStyle(siblings))
	if null {
		v = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
	}
	j := mapIndex(cur, last)
	switch {
	case j < 0:
		addKey(cur, last, v, len(path) == 1)
	case cur.Content[j+1].Kind == yaml.ScalarNode:
		old := cur.Content[j+1]
		old.Tag, old.Value, old.Style = v.Tag, v.Value, v.Style
	default:
		return fmt.Errorf("%s holds a %s, not a single value, so it cannot be set to a scalar (edit shale.yml by hand)", dotted(path), map[yaml.Kind]string{yaml.MappingNode: "mapping", yaml.SequenceNode: "list"}[cur.Content[j+1].Kind])
	}
	return nil
}

// Delete removes the entry at path, with the comment above it, and then any
// mapping or list that is left empty by it (but never a variant). It reports
// whether the entry existed.
func Delete(root *yaml.Node, path []string) bool {
	parent := Lookup(root, path[:len(path)-1])
	if parent == nil {
		return false
	}
	i := mapIndex(parent, path[len(path)-1])
	if i < 0 {
		return false
	}
	parent.Content = append(parent.Content[:i], parent.Content[i+2:]...)
	prune(root, path[:len(path)-1])
	return true
}

// prune deletes the mapping or list at path when it is empty, and so on up,
// stopping at the top level and at a variant.
func prune(root *yaml.Node, path []string) {
	for ; len(path) > 0 && !(path[0] == "variants" && len(path) <= 2); path = path[:len(path)-1] {
		n := Lookup(root, path)
		if n == nil || (n.Kind != yaml.MappingNode && n.Kind != yaml.SequenceNode) || len(n.Content) > 0 {
			return
		}
		parent := Lookup(root, path[:len(path)-1])
		i := mapIndex(parent, path[len(path)-1])
		parent.Content = append(parent.Content[:i], parent.Content[i+2:]...)
	}
}

// Append adds a scalar item to the list at path, creating the list if it is
// missing.
func Append(root *yaml.Node, path []string, item string) error {
	cur := root
	for i, seg := range path {
		if err := open(cur, yaml.MappingNode, dotted(path[:i])); err != nil {
			return err
		}
		j := mapIndex(cur, seg)
		if j < 0 {
			j = addKey(cur, seg, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, i == 0)
		}
		cur = cur.Content[j+1]
	}
	if err := open(cur, yaml.SequenceNode, dotted(path)); err != nil {
		return err
	}
	cur.Content = append(cur.Content, value(item, quoteStyle(cur.Content)))
	return nil
}

// RemoveItem removes the first list item equal to name (see HasItem). It
// reports whether there was one.
func RemoveItem(root *yaml.Node, path []string, name string) bool {
	seq := Lookup(root, path)
	i := itemIndex(seq, name)
	if i < 0 {
		return false
	}
	seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
	prune(root, path)
	return true
}

func dotted(path []string) string { return strings.Join(path, ".") }

var errLayout = errors.New("cannot apply this edit to shale.yml's layout; edit shale.yml by hand")
