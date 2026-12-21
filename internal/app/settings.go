package app

import (
	"context"
	"io"
	"strings"
	"sync"

	"github.com/ssimpson89/shale/internal/engine"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/registry"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

// Settings carries what cmd/shale reads from the environment and flags, so
// nothing under internal/ reads them.
type Settings struct {
	PreviewOnly bool // forbid Python source builds when preparing MCP edits
	metadata    *metadataClients
	CI          bool // require a current lock for builds
	CacheDir    string
	UVOverride  string
	// Engine is auto, docker, podman or buildah; EngineSource says where it
	// came from: flag, env or auto.
	Engine, EngineSource string
	// DockerHost and ContainerHost are the DOCKER_HOST and CONTAINER_HOST
	// values, which can point an engine at a remote host.
	DockerHost, ContainerHost string
	// Mirrors are the registry mirrors from SHALE_REGISTRY_MIRRORS.
	Mirrors registry.Mirrors
	// Progress receives progress lines and the engine's own output; nil drops
	// them.
	Progress io.Writer
	// Driver, when set, is used instead of detecting an engine (tests).
	Driver engine.Engine
	// Getenv reads a Galaxy server's token (see tokenVar). Nil means no
	// tokens.
	Getenv func(string) string
	// Resolve replaces the real resolver (tests: no network). Nil means the
	// real one.
	Resolve func(ctx context.Context, f *spec.File, old *lock.Lock, o resolve.Options) (*lock.Lock, error)
	// Galaxy and PyPI replace the real clients where an edit consults them
	// (shale add collection, shale update). Nil means the real ones.
	Galaxy func(spec.GalaxyServer) resolve.GalaxySource
	PyPI   interface {
		Releases(ctx context.Context, name string) ([]pypi.Release, error)
	}
}

type metadataClients struct {
	galaxy sync.Map // URL and token -> *galaxy.Client
	python sync.Map // URL and token -> *pypi.Client
}

// FreshMetadata scopes release lists to one command or tool call. Copies of
// these settings share lookups within that call, even across variants.
func (s Settings) FreshMetadata() Settings {
	s.metadata = new(metadataClients)
	return s
}

// galaxy returns the client for one Galaxy server: Settings.Galaxy when a test
// set it, else the real one with the token from the environment. A command
// gets one client per server, so what shale add looked up is not asked again
// when it resolves.
func (s Settings) galaxy(g spec.GalaxyServer) resolve.GalaxySource {
	if s.Galaxy != nil {
		return s.Galaxy(g)
	}
	return s.GalaxyClient(g)
}

// GalaxyClient uses the configured server's credentials for interactive searches.
func (s Settings) GalaxyClient(g spec.GalaxyServer) *galaxy.Client {
	token := ""
	if s.Getenv != nil {
		token = s.Getenv(tokenVar(g.Name))
	}
	client := &galaxy.Client{Server: g.URL, Token: token}
	if s.metadata == nil {
		return client
	}
	c, _ := s.metadata.galaxy.LoadOrStore([2]string{g.URL, token}, client)
	return c.(*galaxy.Client)
}

// tokenVar is the environment variable a Galaxy server's token is read from,
// ansible-galaxy's own convention: ANSIBLE_GALAXY_SERVER_<NAME>_TOKEN, with the
// name upper-cased and anything but letters and digits turned into _. shale.yml
// cannot name any other variable.
func tokenVar(server string) string {
	return "ANSIBLE_GALAXY_SERVER_" + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, server) + "_TOKEN"
}

// PyPITokenVar is the environment variable the python.index token is read
// from. It is sent to the index's own scheme and host only, and passed to uv
// in its environment, never on a command line or in a file.
const PyPITokenVar = "SHALE_PYPI_TOKEN"

// index returns the client for a python.index URL, with the token from
// SHALE_PYPI_TOKEN. A command gets one client per index, so a project page is
// read once.
func (s Settings) index(u string) *pypi.Client {
	token := ""
	if s.Getenv != nil {
		token = s.Getenv(PyPITokenVar)
	}
	client := &pypi.Client{Index: u, Token: token}
	if s.metadata == nil {
		return client
	}
	c, _ := s.metadata.python.LoadOrStore([2]string{u, token}, client)
	return c.(*pypi.Client)
}

// releaser lists releases from a python.index: Settings.PyPI when a test set
// it, else the real index.
func (s Settings) releaser(u string) resolve.Releaser {
	if s.PyPI != nil {
		return s.PyPI
	}
	return s.index(u)
}
