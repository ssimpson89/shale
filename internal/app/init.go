package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func starterBase(platform string) string {
	return `# The Ansible execution environment shale builds. Edit it by hand or with
# shale add / shale remove, then run shale build. Every key is described in
# docs/shale.yml.reference in the shale repository.
schema: shale/v1
image: ghcr.io/example/my-ee
version: 0.1.0
# Start with this machine. For both architectures use [linux/amd64, linux/arm64].
# Build each listed platform before running shale push.
platforms: [` + platform + `]
base:
  image: rockylinux/rockylinux:10
`
}

// Starter is the minimal shale.yml with examples as comments.
func Starter(platform string) string {
	return starterBase(platform) + `  # update: true  # Run dnf update before installing packages.
ansible_core: ">=2.20,<2.21"
collections:
  # amazon.aws: "9.5.0"
  # ansible.posix: "2.2.2"
  # community.general: "13.4.0"
# python:
#   packages:
#     requests: ">=2.32"
# system:
#   runtime: [rsync]
# test:
#   commands:
#     - ansible-galaxy collection list
`
}

// Quickstart includes plugins for common file and data tasks. Shale locks
// exact versions at build time, so init needs no network or container engine.
func Quickstart(platform string) string {
	return starterBase(platform) + `  update: true  # Run dnf update before installing packages.

# Rocky 10 ships Python 3.12.
ansible_core: ">=2.21,<2.22"
collections:
  ansible.posix: ">=2,<3"
  community.general: ">=13,<14"

python:
  packages:
    jmespath: ">=1,<2"  # community.general.json_query
system:
  runtime: [rsync]  # RPMs to install with dnf, for ansible.posix.synchronize
`
}

// WriteShaleYml writes data as dir/shale.yml, creating dir when it does not exist.
// It refuses to replace an existing file unless force is set. It returns the
// path written.
func WriteShaleYml(dir string, data []byte, force bool) (string, error) {
	path := filepath.Join(dir, "shale.yml")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("shale.yml already exists in %s (use --force to replace it)", dir)
	}
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}
