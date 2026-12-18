package registry

import (
	"fmt"
	"strings"
)

// Mirrors maps a registry (docker.io, ghcr.io, quay.io) to the mirror that
// serves its images, such as art.corp/dockerhub. shale.lock keeps the canonical
// refs and digests; only what shale and the engine pull from changes. A
// pull-through mirror serves the same digests.
type Mirrors map[string]string

// ParseMirrors reads SHALE_REGISTRY_MIRRORS: registry=mirror pairs separated by
// commas, for example docker.io=art.corp/dockerhub,quay.io=art.corp/quay.
func ParseMirrors(s string) (Mirrors, error) {
	m := Mirrors{}
	for pair := range strings.SplitSeq(s, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		from, to, ok := strings.Cut(pair, "=")
		if !ok || from == "" || to == "" || strings.Contains(from, "/") || strings.Contains(to, "://") {
			return nil, fmt.Errorf("SHALE_REGISTRY_MIRRORS: %q is not registry=mirror, for example docker.io=art.corp/dockerhub", pair)
		}
		m[from] = strings.TrimSuffix(to, "/")
	}
	return m, nil
}

// Qualify spells out ref's registry the way every engine reads it:
// docker.io/library/x for x, docker.io/a/b for a/b.
func Qualify(ref string) string {
	first, _, hasSlash := strings.Cut(ref, "/")
	switch {
	case !hasSlash:
		return "docker.io/library/" + ref
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		return "docker.io/" + ref
	}
	return ref
}

// Apply returns ref pulled through its registry's mirror, or ref unchanged
// when its registry has none.
func (m Mirrors) Apply(ref string) string {
	host, rest, _ := strings.Cut(Qualify(ref), "/")
	if host == "index.docker.io" {
		host = "docker.io"
	}
	if to, ok := m[host]; ok {
		return to + "/" + rest
	}
	return ref
}
