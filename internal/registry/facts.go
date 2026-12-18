package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/ssimpson89/shale/internal/bindep"
	"github.com/ssimpson89/shale/internal/lock"
)

// elFacts maps an EL major version to its glibc and default Python.
var elFacts = map[int]struct{ glibc, python string }{
	8:  {"2.28", "3.6"},
	9:  {"2.34", "3.9"},
	10: {"2.39", "3.12"},
}

// BaseFacts reads the platform's os-release and package manager from img and
// derives the facts the lock records. osRelease is the parsed os-release.
func (c *Client) BaseFacts(ctx context.Context, img lock.ImageLock, platform string) (lock.BaseFacts, map[string]string, error) {
	var zero lock.BaseFacts
	digest, ok := img.Platforms[platform]
	if !ok {
		return zero, nil, fmt.Errorf("%s is not locked for platform %s", img.Ref, platform)
	}
	r, err := name.ParseReference(img.Ref, c.nameOpts()...)
	if err != nil {
		return zero, nil, fmt.Errorf("parse image %q: %w", img.Ref, err)
	}
	bf, err := c.baseFiles(ctx, r.Context().Name()+"@"+digest, digest)
	if err != nil {
		return zero, nil, err
	}
	unsupported := fmt.Errorf("unsupported base %s: shale supports EL8, EL9 and EL10 (rpm-based)", img.Ref)
	if bf.OSRelease == nil {
		return zero, nil, unsupported
	}
	rel := bindep.ParseOSRelease(bf.OSRelease)
	major, err := strconv.Atoi(strings.SplitN(rel["VERSION_ID"], ".", 2)[0])
	if err != nil {
		return zero, rel, unsupported
	}
	f, ok := elFacts[major]
	if !ok {
		return zero, rel, unsupported
	}
	pm := bf.PackageManager
	if pm == "" {
		return zero, rel, fmt.Errorf("base %s has neither /usr/bin/dnf nor /usr/bin/microdnf", img.Ref)
	}
	return lock.BaseFacts{
		PackageManager: pm, Glibc: f.glibc, DefaultPython: f.python,
	}, rel, nil
}

// baseFiles is what BaseFacts reads from an image: its os-release (nil when
// missing) and package manager ("" when neither is there).
type baseFiles struct {
	OSRelease      []byte `json:"os_release"`
	PackageManager string `json:"package_manager"`
}

// baseFiles reads ref's os-release and package manager. Reading means
// unpacking every layer, so the answer is kept under the cache directory by
// manifest digest, which names fixed content, and read from there next time.
func (c *Client) baseFiles(ctx context.Context, ref, digest string) (baseFiles, error) {
	var bf baseFiles
	cached := ""
	if hex, ok := strings.CutPrefix(digest, "sha256:"); ok && c.CacheDir != "" && hexDigest.MatchString(hex) {
		cached = filepath.Join(c.CacheDir, "base-files", hex+".json")
		if b, err := os.ReadFile(cached); err == nil && json.Unmarshal(b, &bf) == nil {
			return bf, nil
		}
	}
	const osr, dnf, microdnf = "/etc/os-release", "/usr/bin/dnf", "/usr/bin/microdnf"
	contents, exists, err := c.ReadFiles(ctx, ref, []string{osr, dnf, microdnf})
	if err != nil {
		return bf, err
	}
	bf.OSRelease = contents[osr]
	switch {
	case exists[dnf]:
		bf.PackageManager = "dnf"
	case exists[microdnf]:
		bf.PackageManager = "microdnf"
	}
	if cached != "" {
		if b, err := json.Marshal(bf); err == nil && os.MkdirAll(filepath.Dir(cached), 0o755) == nil {
			_ = os.WriteFile(cached, b, 0o644) // a cache: a failed write only costs a re-read
		}
	}
	return bf, nil
}

var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
