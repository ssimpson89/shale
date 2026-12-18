// Package bindep parses bindep requirement lines and selects the packages that
// apply to a platform and set of profiles. The selection logic is a port of
// bindep's depends.py (https://opendev.org/opendev/bindep, bindep/depends.py);
// line references in comments are to that file at the master branch.
package bindep

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Term is one profile with its sense: false means the profile was negated
// with "!". (depends.py line 52, the "profile" grammar rule.)
type Term struct {
	Positive bool
	Profile  string
}

// Cond is one selector item. A bare profile has a single Term and Group
// false. A parenthesised group "(a b)" has Group true: every term must hold.
type Cond struct {
	Group bool
	Terms []Term
}

// Entry is one bindep requirement line. Version holds the raw version
// constraint text (for example ">=1.0,<2"); Select never evaluates it, as
// depends.py only uses it when checking installed packages.
type Entry struct {
	Name    string
	Source  string
	Version string
	Conds   []Cond
}

var (
	commentRE = regexp.MustCompile(`(?:^|\s+)#.*$`)
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9/][A-Za-z0-9.+\-_/]+$`) // line 50
	profileRE = regexp.MustCompile(`^!?[a-z0-9:.\-]+$`)                // line 52
	versionRE = regexp.MustCompile(`^(<=|<|!=|==|>=|>)\S+(,(<=|<|!=|==|>=|>)\S+)*$`)
)

// Parse reads bindep text. Blank lines, "# comment" lines and trailing
// comments are ignored (depends.py lines 45-61). source labels every entry.
func Parse(text, source string) ([]Entry, error) {
	var out []Entry
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(commentRE.ReplaceAllString(raw, ""))
		if line == "" {
			continue
		}
		e, err := parseLine(line)
		if err != nil {
			return nil, fmt.Errorf("bindep line %d (%q): %w", i+1, strings.TrimSpace(raw), err)
		}
		e.Source = source
		out = append(out, e)
	}
	return out, nil
}

// ValidName reports whether s is a package name bindep accepts.
func ValidName(s string) bool { return nameRE.MatchString(s) }

func parseLine(line string) (Entry, error) {
	var e Entry
	name, rest := line, ""
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		name, rest = line[:i], strings.TrimSpace(line[i:])
	}
	if !ValidName(name) {
		return e, fmt.Errorf("invalid package name %q", name)
	}
	e.Name = name
	if strings.HasPrefix(rest, "[") {
		end := strings.Index(rest, "]")
		if end < 0 {
			return e, fmt.Errorf("unterminated selector")
		}
		conds, err := parseSelector(rest[1:end])
		if err != nil {
			return e, err
		}
		e.Conds = conds
		rest = strings.TrimSpace(rest[end+1:])
	}
	if rest != "" {
		v := strings.Join(strings.Fields(rest), "")
		if !versionRE.MatchString(v) {
			return e, fmt.Errorf("unexpected text %q after selector", rest)
		}
		e.Version = v
	}
	return e, nil
}

func parseSelector(s string) ([]Cond, error) {
	// Pad parentheses so they tokenise on their own.
	toks := strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(s))
	var conds []Cond
	for i := 0; i < len(toks); i++ {
		switch toks[i] {
		case ")":
			return nil, fmt.Errorf("unbalanced ) in selector")
		case "(":
			c := Cond{Group: true}
			i++
			for ; i < len(toks) && toks[i] != ")"; i++ {
				if toks[i] == "(" {
					return nil, fmt.Errorf("nested group in selector")
				}
				t, err := parseProfile(toks[i])
				if err != nil {
					return nil, err
				}
				c.Terms = append(c.Terms, t)
			}
			if i >= len(toks) {
				return nil, fmt.Errorf("unterminated ( in selector")
			}
			conds = append(conds, c)
		default:
			t, err := parseProfile(toks[i])
			if err != nil {
				return nil, err
			}
			conds = append(conds, Cond{Terms: []Term{t}})
		}
	}
	return conds, nil
}

func parseProfile(tok string) (Term, error) {
	if !profileRE.MatchString(tok) {
		return Term{}, fmt.Errorf("invalid profile %q", tok)
	}
	if strings.HasPrefix(tok, "!") {
		return Term{Positive: false, Profile: tok[1:]}, nil
	}
	return Term{Positive: true, Profile: tok}, nil
}

// ParseOSRelease parses /etc/os-release content (KEY=value, optional single or
// double quotes, "#" comment lines).
func ParseOSRelease(data []byte) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		m[strings.TrimSpace(k)] = v
	}
	return m
}

var parenRE = regexp.MustCompile(`\(([^)]*)\)`)

// codename mirrors distro.codename(): VERSION_CODENAME, else the text in
// parentheses in VERSION (for example "10.1 (Red Quartz)").
func codename(osr map[string]string) string {
	if c := osr["VERSION_CODENAME"]; c != "" {
		return c
	}
	if m := parenRE.FindStringSubmatch(osr["VERSION"]); m != nil {
		return m[1]
	}
	return ""
}

// addBits adds "<id>-<first n words of codename joined by ->" for each prefix
// (codenamebits, line 307) and "<id>-<first n dot parts of release>" for each
// prefix (releasebits, line 314).
func addBits(set map[string]bool, id, codename, release string) {
	words := strings.Fields(codename)
	for i := range words {
		set[id+"-"+strings.Join(words[:i+1], "-")] = true
	}
	if release == "" {
		return
	}
	parts := strings.Split(release, ".")
	for i := range parts {
		set[id+"-"+strings.Join(parts[:i+1], ".")] = true
	}
}

// majorLess reports whether the major version of release is below n. An
// unparseable release counts as not below (depends.py would raise instead).
func majorLess(release string, n int) bool {
	head, _, _ := strings.Cut(release, ".")
	v, err := strconv.Atoi(head)
	return err == nil && v < n
}

var rpmIDs = map[string]bool{
	"amzn": true, "amazonami": true, "centos": true, "rhel": true,
	"redhatenterpriseserver": true, "redhatenterpriseworkstation": true,
	"fedora": true, "opensuseproject": true, "opensuse": true,
	"opensuse-leap": true, "opensuse-tumbleweed": true, "sles": true,
	"suselinux": true, "ol": true, "oracle": true, "rocky": true, "almalinux": true,
}

// Platform derives the "platform:*" profiles depends.py platform_profiles
// (lines 321-454) would report for an os-release file. It covers the RPM
// family exactly and falls back to the id, codename and release atoms (lines
// 348-351) for every other distro. Output is sorted.
func Platform(osr map[string]string) []string {
	// distro.id() is ID lowercased; ol is normalised to oracle by the distro
	// library. Whitespace is removed on line 348.
	id := strings.ToLower(strings.Join(strings.Fields(osr["ID"]), ""))
	if id == "ol" {
		id = "oracle"
	}
	cn := strings.ToLower(codename(osr))
	rel := strings.ToLower(osr["VERSION_ID"])
	set := map[string]bool{id: true}
	addBits(set, id, cn, rel)

	if rpmIDs[id] {
		py := func() {
			if majorLess(rel, 8) {
				set["base-py2"] = true
			} else {
				set["base-py3"] = true
			}
		}
		alias := func(other string) {
			set[other] = true
			addBits(set, other, cn, rel)
		}
		name := strings.ToLower(osr["NAME"])
		// Branch order matches lines 372-433: the first matching branch wins.
		switch {
		case id == "redhatenterpriseserver" || id == "redhatenterpriseworkstation":
			alias("rhel")
			py()
		case id == "rhel" && strings.Contains(name, "server"):
			alias("redhatenterpriseserver")
			py()
		case id == "rhel" && strings.Contains(name, "workstation"):
			alias("redhatenterpriseworkstation")
			py()
		case strings.Contains(id, "amzn"):
			alias("amazonami")
		case strings.Contains(id, "amazonami"):
			alias("amzn")
		case strings.Contains(id, "opensuse"):
			alias("opensuse")
			alias("opensuseproject")
		case strings.Contains(id, "sles"):
			alias("suselinux")
		case strings.Contains(id, "suselinux"):
			alias("sles")
		case strings.Contains(id, "fedora"):
			if majorLess(rel, 23) {
				set["base-py2"] = true
			} else {
				set["base-py3"] = true
			}
		default:
			for _, w := range []string{"centos", "oracle", "rhel", "rocky", "almalinux"} {
				if strings.Contains(id, w) {
					py()
					break
				}
			}
		}
		// Family aliases (lines 434-438): suse or redhat, never both.
		if strings.Contains(id, "suse") || id == "sles" {
			set["suse"] = true
		} else {
			set["redhat"] = true
		}
		set["rpm"] = true
	}

	out := make([]string, 0, len(set))
	for a := range set {
		out = append(out, "platform:"+a)
	}
	sort.Strings(out)
	return out
}

// Select returns the sorted, unique names of the entries active for the given
// platform profiles plus requested profiles. With no requested profiles it
// behaves like the bindep CLI, which requests "default" (__main__.py line 65).
func Select(entries []Entry, platform, profiles []string) []string {
	if len(profiles) == 0 {
		profiles = []string{"default"}
	}
	active := map[string]bool{}
	for _, p := range platform {
		active[p] = true
	}
	for _, p := range profiles {
		active[p] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if !include(e, active) || seen[e.Name] {
			continue
		}
		seen[e.Name] = true
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

// tri is depends.py's trinary vote: false is "definitely no", true is
// "definitely yes", and nil is "no rules present".
type tri *bool

func vote(b bool) tri { return &b }

// include mirrors active_rules (lines 230-249) with the truth table on lines
// 125-137: either side voting no excludes; otherwise include.
func include(e Entry, active map[string]bool) bool {
	platform, user := partition(e.Conds)
	p, u := evaluate(platform, active), evaluate(user, active)
	return (p == nil || *p) && (u == nil || *u)
}

// partition mirrors _partition (lines 160-176). Parenthesised groups always go
// to the user side, even when every term in them is a platform profile; a
// bare profile goes to the platform side only if it starts with "platform:".
func partition(conds []Cond) (platform, user []Cond) {
	for _, c := range conds {
		if c.Group || !strings.HasPrefix(c.Terms[0].Profile, "platform:") {
			user = append(user, c)
		} else {
			platform = append(platform, c)
		}
	}
	return
}

// evaluate mirrors _evaluate (lines 178-215). A negated profile that is active
// vetoes the rule; otherwise the rule passes if a group matched in full or a
// positive profile matched, or if there were no positive profiles and no
// groups (a purely negative selector that did not trigger).
func evaluate(conds []Cond, active map[string]bool) tri {
	if len(conds) == 0 {
		return nil
	}
	var positive, matchFound, groupFound, groupMatch bool
	for _, c := range conds {
		if c.Group {
			groupFound = true
			if matchAll(c.Terms, active) {
				groupMatch = true
			}
			continue
		}
		t := c.Terms[0]
		if t.Positive {
			positive = true
			if active[t.Profile] {
				matchFound = true
			}
		} else if active[t.Profile] {
			return vote(false)
		}
	}
	if groupMatch || matchFound {
		return vote(true)
	}
	return vote(!groupFound && !positive)
}

// matchAll mirrors _match_all (lines 217-228).
func matchAll(terms []Term, active map[string]bool) bool {
	for _, t := range terms {
		if active[t.Profile] != t.Positive {
			return false
		}
	}
	return true
}
