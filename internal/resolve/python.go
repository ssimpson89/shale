package resolve

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pep440"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/spec"
)

// collectionExclusions are requirement names collections may not add (they
// are copied from ansible-builder). They apply to collection-declared lines
// only, never to the user's python.packages.
var collectionExclusions = []string{
	"ansible", "ansible-base", "python", "ansible-core", "tox", "pycodestyle", "yamllint",
	"pylint", "flake8", "pytest", "pytest-xdist", "coverage", "mock", "testinfra",
	"ansible-lint", "molecule", "galaxy-importer", "voluptuous", "yaml", "pyyaml", "json",
}

var reqName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*`)

// lineName returns the normalised project name a requirement line starts
// with, or "" when the line does not start with one.
func lineName(line string) string {
	m := reqName.FindString(strings.TrimSpace(line))
	if m == "" {
		return ""
	}
	return pypi.NormalizeName(m)
}

// PythonRequirements lists the requirements handed to uv for a variant, in
// order: ansible-core, ansible-runner, dumb-init, pip, python.packages,
// receptorctl, then each collection's Python lines (minus the global
// exclusions and python.exclude). Every line carries its source.
func PythonRequirements(r *spec.Merged, coreExact string, cols []lock.CollectionLock) []lock.Requirement {
	d := r.Def
	const user = "shale.yml"
	out := []lock.Requirement{
		{Line: "ansible-core==" + coreExact, Source: user},
		{Line: "ansible-runner" + pep440.WithOperator(d.AnsibleRunner), Source: user},
	}
	out = append(out, lock.Requirement{Line: "dumb-init==1.2.5", Source: user}, lock.Requirement{Line: "pip", Source: user})
	names := make([]string, 0, len(d.Python.Packages))
	for n := range d.Python.Packages {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, lock.Requirement{Line: n + pep440.WithOperator(d.Python.Packages[n]), Source: user})
	}
	if d.Receptor.Version != "" {
		out = append(out, lock.Requirement{Line: "receptorctl==" + d.Receptor.Version, Source: user})
	}

	var exact []string
	var patterns []*regexp.Regexp
	for _, e := range d.Python.Exclude {
		if re, ok := strings.CutPrefix(e, "~"); ok {
			if p, err := regexp.Compile("^(?:" + re + ")"); err == nil {
				patterns = append(patterns, p)
			}
			continue
		}
		exact = append(exact, pypi.NormalizeName(e))
	}
	excluded := func(line string) bool {
		n := lineName(line)
		if n == "" {
			return false // not a plain requirement: left for checkRequirements to reject
		}
		if slices.Contains(collectionExclusions, n) || slices.Contains(exact, n) {
			return true
		}
		for _, p := range patterns {
			if p.MatchString(n) {
				return true
			}
		}
		return false
	}
	for _, c := range cols {
		for _, req := range c.Python {
			if !excluded(req.Line) {
				out = append(out, req)
			}
		}
	}
	return out
}

const (
	reqVer  = `[A-Za-z0-9.*+!_-]+`
	reqOp   = `(?:~=|==|!=|<=|>=|<|>)`
	reqSpec = reqOp + `\s*` + reqVer + `(?:\s*,\s*` + reqOp + `\s*` + reqVer + `)*`
)

// allowedRequirement is a PEP 508 name, optional extras, an optional version
// specifier and an optional environment marker. No "@" and no "/" can occur
// before the marker, so nothing can name a URL or a path.
var allowedRequirement = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?` +
	`(?:\s*\[[A-Za-z0-9._,\s-]*\])?` + `\s*(?:` + reqSpec + `)?` + `\s*(?:;[^\r\n]*)?$`)

var archiveSuffixes = []string{".whl", ".zip", ".tar.gz", ".tgz", ".tar", ".egg"}

func plainRequirement(line string) bool {
	if strings.ContainsAny(line, "\r\n") || !allowedRequirement.MatchString(strings.TrimSpace(line)) {
		return false
	}
	head, _, _ := strings.Cut(line, ";")
	name := strings.ToLower(strings.TrimSpace(head))
	return !slices.ContainsFunc(archiveSuffixes, func(suffix string) bool { return strings.HasSuffix(name, suffix) })
}

// checkRequirements allows a collection-declared line only when it is a plain
// named requirement (name, extras, version specifier, marker). Everything
// else (pip options, URLs, paths, archive file names, line breaks) is
// rejected, because collections are third-party input that uv reads
// verbatim. Lines from shale.yml are the user's own and are not checked.
func checkRequirements(reqs []lock.Requirement) error {
	for _, r := range reqs {
		col, ok := strings.CutPrefix(r.Source, "collection ")
		if !ok {
			continue
		}
		col, _, _ = strings.Cut(col, " ")
		if !plainRequirement(r.Line) {
			return fmt.Errorf("collection %s declares the Python requirement %q, which is not allowed: only a package name with an optional version range and marker is accepted (no options, URLs, paths or archive files)", col, r.Line)
		}
	}
	return nil
}
