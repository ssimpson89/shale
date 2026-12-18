// Package pep440 implements PEP 440 versions and version specifiers, using
// only the standard library. Arbitrary equality (===) is not supported.
package pep440

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is a parsed PEP 440 version.
type Version struct {
	epoch   int
	release []int
	preKind string // "a", "b", "rc" or "" when there is no pre-release segment
	preN    int
	post    *int
	dev     *int
	local   []string
}

var versionRE = regexp.MustCompile(`^v?` +
	`(?:(\d+)!)?` +
	`(\d+(?:\.\d+)*)` +
	`(?:[-_.]?(alpha|a|beta|b|preview|pre|c|rc)[-_.]?(\d+)?)?` +
	`(?:-(\d+)|[-_.]?(post|rev|r)[-_.]?(\d+)?)?` +
	`(?:[-_.]?(dev)[-_.]?(\d+)?)?` +
	`(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

// Parse parses a PEP 440 version, accepting the permitted alternate spellings.
func Parse(s string) (Version, error) {
	m := versionRE.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return Version{}, fmt.Errorf("invalid PEP 440 version %q", s)
	}
	var v Version
	v.epoch = atoi(m[1])
	for _, p := range strings.Split(m[2], ".") {
		v.release = append(v.release, atoi(p))
	}
	switch m[3] {
	case "alpha", "a":
		v.preKind = "a"
	case "beta", "b":
		v.preKind = "b"
	case "c", "rc", "pre", "preview":
		v.preKind = "rc"
	}
	v.preN = atoi(m[4])
	switch {
	case m[5] != "":
		n := atoi(m[5])
		v.post = &n
	case m[6] != "":
		n := atoi(m[7])
		v.post = &n
	}
	if m[8] != "" {
		n := atoi(m[9])
		v.dev = &n
	}
	if m[10] != "" {
		v.local = strings.Split(strings.NewReplacer("-", ".", "_", ".").Replace(m[10]), ".")
	}
	return v, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// IsPrerelease reports whether v is a pre-release or a development release.
func (v Version) IsPrerelease() bool { return v.preKind != "" || v.dev != nil }

// String returns the normalised form.
func (v Version) String() string {
	var b strings.Builder
	if v.epoch != 0 {
		fmt.Fprintf(&b, "%d!", v.epoch)
	}
	for i, n := range v.release {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.Itoa(n))
	}
	if v.preKind != "" {
		fmt.Fprintf(&b, "%s%d", v.preKind, v.preN)
	}
	if v.post != nil {
		fmt.Fprintf(&b, ".post%d", *v.post)
	}
	if v.dev != nil {
		fmt.Fprintf(&b, ".dev%d", *v.dev)
	}
	if len(v.local) > 0 {
		b.WriteString("+" + strings.Join(v.local, "."))
	}
	return b.String()
}

// Compare returns -1, 0 or 1 following PEP 440 ordering.
func (v Version) Compare(o Version) int {
	if c := cmpInt(v.epoch, o.epoch); c != 0 {
		return c
	}
	if c := cmpRelease(v.release, o.release); c != 0 {
		return c
	}
	if c := cmpInt(v.preRank(), o.preRank()); c != 0 {
		return c
	}
	if c := cmpInt(v.preKindRank(), o.preKindRank()); c != 0 {
		return c
	}
	if c := cmpInt(v.preN, o.preN); c != 0 {
		return c
	}
	if c := cmpOpt(v.post, o.post, -1); c != 0 {
		return c
	}
	if c := cmpOpt(v.dev, o.dev, 1<<62); c != 0 {
		return c
	}
	return cmpLocal(v.local, o.local)
}

// preRank orders the pre-release slot: a bare dev release sorts before any
// pre-release, a final or post release sorts after all of them.
func (v Version) preRank() int {
	switch {
	case v.preKind == "" && v.post == nil && v.dev != nil:
		return -1
	case v.preKind == "":
		return 1
	}
	return 0
}

func (v Version) preKindRank() int {
	switch v.preKind {
	case "a":
		return 0
	case "b":
		return 1
	case "rc":
		return 2
	}
	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpOpt(a, b *int, missing int) int {
	x, y := missing, missing
	if a != nil {
		x = *a
	}
	if b != nil {
		y = *b
	}
	return cmpInt(x, y)
}

func cmpRelease(a, b []int) int {
	n := max(len(a), len(b))
	for i := range n {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if c := cmpInt(x, y); c != 0 {
			return c
		}
	}
	return 0
}

func cmpLocal(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return cmpInt(len(a), len(b))
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		x, xerr := strconv.Atoi(a[i])
		y, yerr := strconv.Atoi(b[i])
		switch {
		case xerr == nil && yerr == nil:
			if c := cmpInt(x, y); c != 0 {
				return c
			}
		case xerr == nil:
			return 1
		case yerr == nil:
			return -1
		default:
			if c := strings.Compare(a[i], b[i]); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(a), len(b))
}
