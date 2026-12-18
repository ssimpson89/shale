package uv

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ssimpson89/shale/internal/fetch"
)

// Version is the uv release shale drives.
const Version = "0.13.15"

// downloadBase is the release download URL prefix; tests replace it.
var downloadBase = "https://github.com/astral-sh/uv/releases/download/" + Version

var checksums = map[string]string{
	"aarch64-apple-darwin":      "fd5de59c5e2bb987ee79ecfc4176973a0ad0befa8a8833e2dbf09a17678a6c21",
	"x86_64-apple-darwin":       "75e3ab5a3697d6dcc63c1a164d22e1737b7f3d14f81ee0a139eae6727f95def5",
	"aarch64-unknown-linux-gnu": "9c7ffc5ef480251577f6388ef1c09b5d717a61df5b23bdbd03ebf63ee9102767",
	"x86_64-unknown-linux-gnu":  "0bfe1e1319fcf977189b2cae1e39de6525f9412714a580b5c6d209d03e7dceab",
}

func hostTarget() (string, error) {
	var arch string
	switch runtime.GOARCH {
	case "arm64":
		arch = "aarch64"
	case "amd64":
		arch = "x86_64"
	default:
		return "", fmt.Errorf("no uv build for architecture %s", runtime.GOARCH)
	}
	switch runtime.GOOS {
	case "darwin":
		return arch + "-apple-darwin", nil
	case "linux":
		return arch + "-unknown-linux-gnu", nil
	}
	return "", fmt.Errorf("no uv build for operating system %s", runtime.GOOS)
}

// Ensure returns the path of a uv binary of exactly Version. A non-empty
// override is used as is after its version is checked; otherwise the
// release is downloaded to <cacheDir>/uv/<Version>/ and verified against
// its pinned SHA-256 before anything is extracted.
func Ensure(ctx context.Context, cacheDir, override string) (string, error) {
	if override != "" {
		vc := exec.CommandContext(ctx, override, "--version")
		vc.Env = uvEnv()
		out, err := vc.Output()
		if err != nil {
			return "", fmt.Errorf("SHALE_UV: run %s --version: %w", override, err)
		}
		fields := strings.Fields(string(out))
		found := ""
		if len(fields) >= 2 && fields[0] == "uv" {
			found = fields[1]
		}
		if found != Version {
			if found == "" {
				found = strings.TrimSpace(string(out))
			}
			return "", fmt.Errorf("SHALE_UV points at uv %s; shale needs uv %s", found, Version)
		}
		return override, nil
	}

	target, err := hostTarget()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cacheDir, "uv", Version)
	bin := filepath.Join(dir, "uv")
	if st, err := os.Stat(bin); err == nil && st.Mode().IsRegular() {
		return bin, nil
	}
	want := checksums[target]
	if want == "" {
		return "", fmt.Errorf("no pinned checksum for %s", target)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	url := downloadBase + "/uv-" + target + ".tar.gz"
	archivePath := filepath.Join(dir, "uv-"+target+".tar.gz")
	defer os.Remove(archivePath)
	if err := new(fetch.Client).Download(ctx, url, want, archivePath); err != nil {
		return "", fmt.Errorf("download uv (or set SHALE_UV to a uv %s binary): %w", Version, err)
	}
	archive, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer archive.Close()

	gz, err := gzip.NewReader(archive)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			return "", fmt.Errorf("uv binary not found in %s", url)
		}
		if err != nil {
			return "", err
		}
		if hd.Typeflag != tar.TypeReg || path.Base(hd.Name) != "uv" {
			continue
		}
		tmp, err := os.CreateTemp(dir, "uv-bin-*")
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		if _, err := io.Copy(tmp, tr); err != nil {
			tmp.Close()
			return "", err
		}
		if err := tmp.Chmod(0o755); err != nil {
			tmp.Close()
			return "", err
		}
		if err := tmp.Close(); err != nil {
			return "", err
		}
		if err := os.Rename(tmp.Name(), bin); err != nil {
			return "", err
		}
		return bin, nil
	}
}
