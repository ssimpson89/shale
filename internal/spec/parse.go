package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// ParseError is a problem in shale.yml, with the line it was found on.
type ParseError struct {
	Line int
	Msg  string
}

func (e *ParseError) Error() string { return fmt.Sprintf("shale.yml:%d: %s", e.Line, e.Msg) }

// Parse parses shale.yml strictly: anchors, aliases and merge keys are rejected,
// as are keys the format does not define.
func Parse(data []byte) (*File, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil && err != io.EOF {
		return nil, wrapYAMLError(err)
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("shale.yml: more than one YAML document; shale.yml must hold exactly one")
	}
	if doc.Kind == 0 {
		return nil, &ParseError{Line: 1, Msg: "file is empty"}
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil, &ParseError{Line: root.Line, Msg: "top level must be a mapping"}
	}
	if err := rejectAnchors(root); err != nil {
		return nil, err
	}
	var f File
	if err := checkKeys(root, reflect.TypeOf(f), ""); err != nil {
		return nil, err
	}
	// The walker above gives the precise message; the library's strict decode
	// guards the same contract.
	if err := yaml.Load(data, &f, yaml.WithKnownFields()); err != nil {
		return nil, wrapYAMLError(err)
	}
	for name, v := range f.Variants {
		if v == nil {
			f.Variants[name] = &Variant{}
		}
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "variants" {
			continue
		}
		vm := root.Content[i+1]
		for j := 0; vm.Kind == yaml.MappingNode && j+1 < len(vm.Content); j += 2 {
			f.VariantOrder = append(f.VariantOrder, vm.Content[j].Value)
		}
	}
	return &f, nil
}

const anchorMsg = "YAML anchors, aliases and merge keys are not supported (the tool edits this file and cannot keep them intact)"

func rejectAnchors(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return &ParseError{Line: n.Line, Msg: anchorMsg}
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Value == "<<" {
				return &ParseError{Line: k.Line, Msg: anchorMsg}
			}
		}
	}
	for _, c := range n.Content {
		if err := rejectAnchors(c); err != nil {
			return err
		}
	}
	return nil
}

// checkKeys walks node alongside the Go type it decodes into and reports
// the first key that type does not define, or the first value of the wrong
// shape (a list where a map goes), in plain words with the path. path is
// where n is, "" for the top level.
func checkKeys(n *yaml.Node, t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	want, got := shapeOf(t), map[yaml.Kind]string{yaml.MappingNode: "map", yaml.SequenceNode: "list", yaml.ScalarNode: "single value"}[n.Kind]
	if got != "" && want != got && !(got == "single value" && reflect.PointerTo(t).Implements(unmarshaler)) {
		return &ParseError{Line: n.Line, Msg: fmt.Sprintf("%s is a %s, not a %s, for example:\n%s", path, want, got, example(path, want))}
	}
	child := func(k string) string {
		if path == "" {
			return k
		}
		return path + "." + k
	}
	switch {
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Struct:
		fields := map[string]reflect.Type{}
		collectFields(t, fields)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			ft, ok := fields[k.Value]
			if !ok {
				msg := fmt.Sprintf("%s: unknown key", child(k.Value))
				if near := nearest(k.Value, fields); near != "" {
					msg += fmt.Sprintf(" (did you mean %s?)", near)
				}
				return &ParseError{Line: k.Line, Msg: msg}
			}
			if err := checkKeys(v, ft, child(k.Value)); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Map:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := checkKeys(n.Content[i+1], t.Elem(), child(n.Content[i].Value)); err != nil {
				return err
			}
		}
	case n.Kind == yaml.SequenceNode && t.Kind() == reflect.Slice:
		for i, c := range n.Content {
			if err := checkKeys(c, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

var unmarshaler = reflect.TypeOf((*yaml.Unmarshaler)(nil)).Elem()

// shapeOf is how a value of type t is written: map, list or single value.
func shapeOf(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		return "map"
	case reflect.Slice:
		return "list"
	}
	return "single value"
}

// examples show the keys people most often write in the wrong shape.
var examples = map[string]string{
	"base":        "base:\n  image: rockylinux/rockylinux:10",
	"collections": "collections:\n  community.general: \">=9\"",
	"packages":    "packages:\n  boto3: \">=1.34\"",
	"platforms":   "platforms: [linux/amd64]",
	"runtime":     "runtime: [git-core]",
	"compile":     "compile: [gcc]",
	"commands":    "commands:\n  - ansible --version",
}

// example is a short shale.yml snippet for the key at path, indented.
func example(path, shape string) string {
	key := path[strings.LastIndexAny(path, ".]")+1:]
	ex, ok := examples[key]
	if !ok {
		ex = map[string]string{"map": key + ":\n  name: value", "list": key + ": [a, b]", "single value": key + ": value"}[shape]
	}
	return "  " + strings.ReplaceAll(ex, "\n", "\n  ")
}

// nearest is the field name closest to key, when one is a small typo away.
func nearest(key string, fields map[string]reflect.Type) string {
	best, bestD := "", 3
	for f := range fields {
		if d := distance(key, f); d < bestD || (d == bestD && f < best) {
			best, bestD = f, d
		}
	}
	return best
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := []int{i}
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur = append(cur, min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost))
		}
		prev = cur
	}
	return prev[len(b)]
}

func collectFields(t reflect.Type, out map[string]reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		tag := sf.Tag.Get("yaml")
		name, opts, _ := strings.Cut(tag, ",")
		switch {
		case name == "-":
		case opts == "inline":
			collectFields(sf.Type, out)
		case name != "":
			out[name] = sf.Type
		}
	}
}

var yamlLine = regexp.MustCompile(`line (\d+): (.*)`)

func wrapYAMLError(err error) error {
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		line, _ := strconv.Atoi(m[1])
		return &ParseError{Line: line, Msg: m[2]}
	}
	return &ParseError{Line: 1, Msg: strings.TrimPrefix(msg, "yaml: ")}
}

// UnmarshalYAML reads a collection written as a version string or as
// {version, source}.
func (c *CollectionReq) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*c = CollectionReq{Version: n.Value}
		return nil
	}
	type plain CollectionReq
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*c = CollectionReq(p)
	return nil
}

// UnmarshalYAML reads an rpm written as a name or as {name, repo}.
func (p *SystemPkg) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*p = SystemPkg{Name: n.Value}
		return nil
	}
	type plain SystemPkg
	var v plain
	if err := n.Decode(&v); err != nil {
		return err
	}
	*p = SystemPkg(v)
	return nil
}

// UnmarshalYAML reads one command or a list of commands.
func (r *RunList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*r = RunList{n.Value}
		return nil
	}
	var l []string
	if err := n.Decode(&l); err != nil {
		return err
	}
	*r = l
	return nil
}
