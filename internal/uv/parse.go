// Package uv downloads a pinned uv binary and drives `uv pip compile`.
package uv

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ssimpson89/shale/internal/lock"
)

var pinLine = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)==(\S+?)(?:\s*\\)?$`)

// ParseCompiled parses the output of `uv pip compile --generate-hashes`.
// Hashes keep their "sha256:" prefix. Via lists every name in the "# via"
// annotation, single-line or multi-line, verbatim (so "-r <file>" entries
// are kept).
func ParseCompiled(text string) ([]lock.PythonPin, error) {
	var pins []lock.PythonPin
	cur := -1
	inVia := false
	for n, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, " \t\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			inVia = false
		case strings.HasPrefix(trimmed, "--hash="):
			if cur < 0 {
				return nil, fmt.Errorf("line %d: hash before any package", n+1)
			}
			pins[cur].Hashes = append(pins[cur].Hashes, strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "--hash="), "\\")))
			inVia = false
		case strings.HasPrefix(trimmed, "# via"):
			if cur < 0 {
				return nil, fmt.Errorf("line %d: via before any package", n+1)
			}
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "# via"))
			if rest == "" {
				inVia = true
			} else {
				pins[cur].Via = append(pins[cur].Via, rest)
				inVia = false
			}
		case inVia && strings.HasPrefix(trimmed, "#"):
			pins[cur].Via = append(pins[cur].Via, strings.TrimSpace(strings.TrimPrefix(trimmed, "#")))
		case strings.HasPrefix(trimmed, "#"):
			// other comment
		default:
			m := pinLine.FindStringSubmatch(trimmed)
			if m == nil {
				return nil, fmt.Errorf("line %d: unrecognised line %q", n+1, trimmed)
			}
			pins = append(pins, lock.PythonPin{Name: m[1], Version: m[2]})
			cur = len(pins) - 1
			inVia = false
		}
	}
	return pins, nil
}
