package pypi

import (
	"strconv"
	"strings"
)

// Target describes the interpreter and platform a wheel must install on.
type Target struct {
	PythonMinor int    // 3.<PythonMinor>
	Arch        string // x86_64 or aarch64
	GlibcMinor  int    // 2.<GlibcMinor>
}

// WheelCompatible reports whether a wheel filename's tags fit t. Compressed
// tag sets (a.b) are compatible when any combination fits.
func WheelCompatible(filename string, t Target) bool { return rank(filename, t) >= 0 }

// Best returns the wheel among filenames that pip would pick for t: the most
// specific ABI (cp3N, then abi3, then none), then the newest glibc. Ties go
// to the first in sorted order. "" when none fits.
func Best(filenames []string, t Target) string {
	best, score := "", -1
	for _, f := range filenames {
		if r := rank(f, t); r > score || (r == score && r >= 0 && f < best) {
			best, score = f, r
		}
	}
	return best
}

// rank scores a wheel for t, higher is more specific; -1 when it does not
// fit.
func rank(filename string, t Target) int {
	base, ok := strings.CutSuffix(filename, ".whl")
	if !ok {
		return -1
	}
	parts := strings.Split(base, "-")
	if len(parts) != 5 && len(parts) != 6 {
		return -1
	}
	py, abis, plats := strings.Split(parts[len(parts)-3], "."), strings.Split(parts[len(parts)-2], "."), strings.Split(parts[len(parts)-1], ".")

	abiScore, abi3 := -1, false
	for _, a := range abis {
		switch a {
		case "none":
			abiScore = max(abiScore, 0)
		case "abi3":
			abiScore, abi3 = max(abiScore, 1), true
		case "cp3" + strconv.Itoa(t.PythonMinor):
			abiScore = 2
		}
	}
	if abiScore < 0 {
		return -1
	}
	pyOK := false
	for _, p := range py {
		if pythonTagOK(p, abi3, t) {
			pyOK = true
		}
	}
	if !pyOK {
		return -1
	}
	platScore := -1
	for _, p := range plats {
		platScore = max(platScore, platformScore(p, t))
	}
	if platScore < 0 {
		return -1
	}
	return abiScore*1000 + platScore
}

func pythonTagOK(tag string, abi3 bool, t Target) bool {
	if tag == "py3" {
		return true
	}
	if n, ok := strings.CutPrefix(tag, "py3"); ok {
		v, err := strconv.Atoi(n)
		return err == nil && v <= t.PythonMinor
	}
	if n, ok := strings.CutPrefix(tag, "cp3"); ok {
		v, err := strconv.Atoi(n)
		if err != nil {
			return false
		}
		return v == t.PythonMinor || (abi3 && v <= t.PythonMinor)
	}
	return false
}

// platformScore is 0 for any, the glibc minor for a manylinux tag that fits
// (plus one, so it beats any), and -1 for a tag that does not fit.
func platformScore(p string, t Target) int {
	if p == "any" {
		return 0
	}
	legacy := map[string]int{"manylinux1_": 5, "manylinux2010_": 12, "manylinux2014_": 17}
	for prefix, glibc := range legacy {
		if arch, ok := strings.CutPrefix(p, prefix); ok {
			if arch == t.Arch && glibc <= t.GlibcMinor {
				return glibc + 1
			}
			return -1
		}
	}
	if rest, ok := strings.CutPrefix(p, "manylinux_2_"); ok {
		n, arch, ok := strings.Cut(rest, "_")
		if !ok || arch != t.Arch {
			return -1
		}
		if v, err := strconv.Atoi(n); err == nil && v <= t.GlibcMinor {
			return v + 1
		}
	}
	return -1
}
