package containerfile

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ssimpson89/shale/internal/lock"
)

// Galaxy tarballs are network input. These caps make a hostile archive fail
// with an error instead of filling memory or disk. They are variables so
// tests can lower them.
var (
	maxTotalBytes int64 = 512 << 20 // all member bodies together
	maxFileBytes  int64 = 256 << 20 // one member body
)

const (
	maxMembers = 100000
	// streamSlack is allowed on top of maxTotalBytes for tar headers and padding.
	streamSlack = 64 << 20
)

// CollectionCachePath is where shale caches a collection's Galaxy tarball.
func CollectionCachePath(cacheDir, name, version string) string {
	ns, n, _ := strings.Cut(name, ".")
	return filepath.Join(cacheDir, "collections", ns+"-"+n+"-"+version+".tar.gz")
}

type capReader struct {
	r io.Reader
	n int64
}

var errCap = errors.New("decompressed size limit exceeded")

func (c *capReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, errCap
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

// memberPath validates a tar member name and returns it relative to the
// collection root. An empty result means the collection root itself.
func memberPath(name, ns, coll string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\\x00") {
		return "", fmt.Errorf("member %q has an invalid name", name)
	}
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("member %q has an absolute path", name)
	}
	if slices.Contains(strings.Split(name, "/"), "..") {
		return "", fmt.Errorf("member %q contains a .. component", name)
	}
	clean := path.Clean(name)
	if clean == "." {
		return "", nil
	}
	if first, _, _ := strings.Cut(clean, "/"); first == "ansible_collections" {
		root := "ansible_collections/" + ns + "/" + coll
		switch {
		case clean == root:
			return "", nil
		case strings.HasPrefix(clean, root+"/"):
			return strings.TrimPrefix(clean, root+"/"), nil
		default:
			return "", fmt.Errorf("member %q is outside %s/", name, root)
		}
	}
	return clean, nil
}

// extractCollection checks the cached Galaxy tarball src against c.SHA256 and
// unpacks it into dest, which becomes
// /usr/share/ansible/collections/ansible_collections/<ns>/<name> in the image.
// Members under a galaxy.strip directory are left out. Every write goes
// through os.Root, so the operating system refuses any path that would leave
// dest, however the tarball arranges its symlinks. Hard links are refused and
// the sizes are capped. dest is removed again when anything fails.
func extractCollection(src string, c lock.CollectionLock, strip []string, dest string) (err error) {
	defer func() {
		if err != nil {
			os.RemoveAll(dest)
			err = fmt.Errorf("collection %s %s: %w", c.Name, c.Version, err)
		}
	}()
	ns, coll, _ := strings.Cut(c.Name, ".")
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("%w (run shale build to download it)", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	want := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(c.SHA256), "sha256:"))
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("cached tarball sha256 is %s, shale.lock has %s", got, want)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(&capReader{r: gz, n: maxTotalBytes + streamSlack})
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()

	var total int64
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading tarball: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if n >= maxMembers {
			return fmt.Errorf("more than %d members", maxMembers)
		}
		rel, err := memberPath(hdr.Name, ns, coll)
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("member %q is a hard link; hard links are not accepted", hdr.Name)
		}
		if rel == "" {
			if hdr.Typeflag == tar.TypeDir {
				continue
			}
			return fmt.Errorf("member %q names the collection root", hdr.Name)
		}
		if first, _, _ := strings.Cut(rel, "/"); slices.Contains(strip, first) {
			continue
		}
		name := filepath.FromSlash(rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			// Galaxy tarballs carry a few relative symlinks (for example
			// docs/docsite/rst/CHANGELOG.rst). Where one points is not checked:
			// the root refuses to follow it out of dest.
			if err = root.MkdirAll(filepath.Dir(name), 0o755); err == nil {
				err = root.Symlink(hdr.Linkname, name)
			}
		case tar.TypeReg:
			if hdr.Size > maxFileBytes {
				return fmt.Errorf("member %q is %d bytes, over the %d byte limit per file", hdr.Name, hdr.Size, maxFileBytes)
			}
			if total += hdr.Size; total > maxTotalBytes {
				return fmt.Errorf("members add up to more than the %d byte limit", maxTotalBytes)
			}
			err = writeMember(root, tr, name, hdr.Mode&0o111 != 0)
		default:
			return fmt.Errorf("member %q has unsupported type %q", hdr.Name, string(hdr.Typeflag))
		}
		if err != nil {
			return fmt.Errorf("member %q: %w", hdr.Name, err)
		}
	}
}

// writeMember creates a new file in root from r. It fails when the name is
// already taken, so a member that appears twice is an error.
func writeMember(root *os.Root, r io.Reader, name string, exec bool) error {
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if exec {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil { // the umask must not strip the bits
		f.Close()
		return err
	}
	return f.Close()
}
