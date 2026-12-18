package pep440

import (
	"fmt"
	"strings"
)

type clause struct {
	op       string
	v        Version
	wildcard bool // ==V.* or !=V.*
}

// Specifier is a comma-separated set of version clauses. The zero value
// matches any non-prerelease version.
type Specifier struct {
	clauses []clause
}

var operators = []string{"~=", "==", "!=", "<=", ">=", "<", ">"}

// WithOperator turns a bare version ("2.16.3") into an exact pin ("==2.16.3")
// and leaves anything else as it is. shale.yml allows the short form wherever it
// takes a specifier; this is the one place that says what it means.
func WithOperator(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && s[0] >= '0' && s[0] <= '9' {
		return "==" + s
	}
	return s
}

// ParseSpecifier parses a specifier such as ">=2.16.14,<2.17" or a bare
// version (see WithOperator). The empty string means any version.
func ParseSpecifier(s string) (Specifier, error) {
	var spec Specifier
	s = WithOperator(s)
	if strings.TrimSpace(s) == "" {
		return spec, nil
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "===") {
			return Specifier{}, fmt.Errorf("invalid specifier %q: arbitrary equality (===) is not supported", s)
		}
		var c clause
		for _, op := range operators {
			if strings.HasPrefix(part, op) {
				c.op = op
				break
			}
		}
		if c.op == "" {
			return Specifier{}, fmt.Errorf("invalid specifier clause %q: missing operator", part)
		}
		ver := strings.TrimSpace(part[len(c.op):])
		if strings.HasSuffix(ver, ".*") {
			if c.op != "==" && c.op != "!=" {
				return Specifier{}, fmt.Errorf("invalid specifier clause %q: .* is only allowed with == and !=", part)
			}
			c.wildcard = true
			ver = strings.TrimSuffix(ver, ".*")
		}
		v, err := Parse(ver)
		if err != nil {
			return Specifier{}, fmt.Errorf("invalid specifier clause %q: %w", part, err)
		}
		if c.wildcard && (v.preKind != "" || v.post != nil || v.dev != nil || len(v.local) > 0) {
			return Specifier{}, fmt.Errorf("invalid specifier clause %q: .* needs a plain release", part)
		}
		if c.op == "~=" && len(v.release) < 2 {
			return Specifier{}, fmt.Errorf("invalid specifier clause %q: ~= needs at least two release segments", part)
		}
		c.v = v
		spec.clauses = append(spec.clauses, c)
	}
	return spec, nil
}

// Contains reports whether v satisfies every clause. Pre-releases are
// excluded unless a clause in the specifier itself names a pre-release.
func (s Specifier) Contains(v Version) bool {
	if v.IsPrerelease() {
		named := false
		for _, c := range s.clauses {
			if c.v.IsPrerelease() {
				named = true
				break
			}
		}
		if !named {
			return false
		}
	}
	for _, c := range s.clauses {
		if !c.matches(v) {
			return false
		}
	}
	return true
}

// Empty reports whether no version can satisfy s, judged by its bounds: the
// highest lower bound is above the lowest upper bound, or equal to it with
// either one exclusive (">=14,<13", "==2.0,>2.0").
func (s Specifier) Empty() bool {
	var lo, hi *Version
	loEx, hiEx := false, false
	lower := func(v Version, ex bool) {
		if lo == nil || v.Compare(*lo) > 0 || (v.Compare(*lo) == 0 && ex) {
			lo, loEx = &v, ex
		}
	}
	upper := func(v Version, ex bool) {
		if hi == nil || v.Compare(*hi) < 0 || (v.Compare(*hi) == 0 && ex) {
			hi, hiEx = &v, ex
		}
	}
	for _, c := range s.clauses {
		switch {
		case c.op == ">=" || c.op == "~=":
			lower(c.v, false)
		case c.op == ">":
			lower(c.v, true)
		case c.op == "<=":
			upper(c.v, false)
		case c.op == "<":
			upper(c.v, true)
		case c.op == "==" && !c.wildcard:
			lower(c.v, false)
			upper(c.v, false)
		}
	}
	if lo == nil || hi == nil {
		return false
	}
	d := lo.Compare(*hi)
	return d > 0 || (d == 0 && (loEx || hiEx))
}

func (c clause) matches(v Version) bool {
	switch c.op {
	case "==":
		return c.equal(v)
	case "!=":
		return !c.equal(v)
	case ">=":
		return public(v).Compare(c.v) >= 0
	case "<=":
		return public(v).Compare(c.v) <= 0
	case "<":
		// <V excludes pre-releases of V unless V is itself a pre-release.
		if !c.v.IsPrerelease() && v.IsPrerelease() && cmpRelease(v.release, c.v.release) == 0 && v.epoch == c.v.epoch {
			return false
		}
		return public(v).Compare(c.v) < 0
	case ">":
		// >V excludes post-releases of V unless V is itself a post-release,
		// and never matches a local version of V.
		if c.v.post == nil && v.post != nil && v.epoch == c.v.epoch && cmpRelease(v.release, c.v.release) == 0 {
			return false
		}
		if len(v.local) > 0 && public(v).Compare(c.v) == 0 {
			return false
		}
		return v.Compare(c.v) > 0
	case "~=":
		prefix := c.v.release[:len(c.v.release)-1]
		return public(v).Compare(c.v) >= 0 && v.epoch == c.v.epoch && hasPrefix(v.release, prefix)
	}
	return false
}

func (c clause) equal(v Version) bool {
	if c.wildcard {
		return v.epoch == c.v.epoch && hasPrefix(v.release, c.v.release)
	}
	if len(c.v.local) == 0 {
		v = public(v)
	}
	return v.Compare(c.v) == 0
}

// hasPrefix reports whether release starts with prefix, padding with zeros.
func hasPrefix(release, prefix []int) bool {
	for i, p := range prefix {
		got := 0
		if i < len(release) {
			got = release[i]
		}
		if got != p {
			return false
		}
	}
	return true
}

func public(v Version) Version {
	v.local = nil
	return v
}

// Newest returns the newest non-prerelease entry of versions that s contains.
// Entries that do not parse are skipped.
func Newest(versions []string, s Specifier) (string, bool) {
	var best Version
	var bestStr string
	found := false
	for _, raw := range versions {
		v, err := Parse(raw)
		if err != nil || v.IsPrerelease() || !s.Contains(v) {
			continue
		}
		if !found || v.Compare(best) > 0 {
			best, bestStr, found = v, raw, true
		}
	}
	return bestStr, found
}
