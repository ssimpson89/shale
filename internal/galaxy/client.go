// Package galaxy is a small client for the Ansible Galaxy v3 collections API.
package galaxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ssimpson89/shale/internal/fetch"
)

// ErrNotFound is wrapped by the error for a 404 answer.
var ErrNotFound = fetch.ErrNotFound

// maxPages caps how many pages ListVersions follows, so a server whose
// links.next never ends cannot hold shale forever. A var so tests can lower it.
var maxPages = 1000

var namePart = regexp.MustCompile(`^[a-z0-9_]+$`)

// CheckName reports whether name is a valid collection name: namespace.name,
// each part lower-case letters, digits and underscores. Names come from
// shale.yml and from server-supplied dependency lists, and reach URLs and cache
// paths, so nothing else is accepted. It is the one collection-name rule.
func CheckName(name string) error {
	ok := func(s string) bool {
		ns, n, _ := strings.Cut(s, ".")
		return namePart.MatchString(ns) && namePart.MatchString(n)
	}
	if !ok(name) {
		if ok(strings.ToLower(name)) {
			return fmt.Errorf("invalid collection name %q: collection names are lower case, write %s", name, strings.ToLower(name))
		}
		return fmt.Errorf("invalid collection name %q (expected namespace.name with lower-case letters, digits and underscores)", name)
	}
	return nil
}

// Client talks to one Galaxy server. Server is the API root, for example
// https://galaxy.ansible.com/api/. Token is optional and only ever sent to
// Server's scheme and host (see fetch.Client). HTTP replaces the underlying
// client (tests).
type Client struct {
	Server, Token string
	HTTP          *http.Client

	mu    sync.Mutex
	f     *fetch.Client
	cache map[string][]byte // GET responses by URL: one Client per run, and Galaxy data does not change within one
}

type VersionSummary struct{ Version, RequiresAnsible string }

type VersionDetail struct {
	Namespace, Name, Version, RequiresAnsible, DownloadURL, SHA256 string
	Dependencies                                                   map[string]string
}

func (c *Client) fetch() *fetch.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.f == nil {
		c.f = &fetch.Client{AuthURL: c.Server, HTTP: c.HTTP}
		if c.Token != "" {
			c.f.Auth = "Token " + c.Token
		}
	}
	return c.f
}

// explain adds what to do to an error from a server that stayed busy or
// unreachable.
func (c *Client) explain(err error) error {
	if errors.Is(err, fetch.ErrUnavailable) {
		return fmt.Errorf("Galaxy server %s unavailable or rate-limiting; shale.lock unchanged, retry later or set a token: %w", c.Server, err)
	}
	return err
}

func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	c.mu.Lock()
	b, ok := c.cache[u]
	c.mu.Unlock()
	if !ok {
		var err error
		if b, err = c.fetch().Bytes(ctx, u); err != nil {
			return c.explain(err)
		}
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("GET %s: decoding response: %w", u, err)
	}
	if !ok {
		c.mu.Lock()
		if c.cache == nil {
			c.cache = map[string][]byte{}
		}
		c.cache[u] = b
		c.mu.Unlock()
	}
	return nil
}

// base returns the v3 API root advertised by this server.
func (c *Client) base(ctx context.Context) (string, error) {
	root := strings.TrimRight(c.Server, "/") + "/"
	var d struct {
		Available map[string]string `json:"available_versions"`
	}
	if err := c.getJSON(ctx, root, &d); err != nil {
		return "", err
	}
	v3, ok := d.Available["v3"]
	if !ok {
		return "", fmt.Errorf("%s does not offer the v3 API", root)
	}
	return root + v3, nil
}

// ListVersions returns every version of namespace.name, newest first as the
// server orders them, following links.next across pages.
func (c *Client) ListVersions(ctx context.Context, namespace, name string) ([]VersionSummary, error) {
	if err := CheckName(namespace + "." + name); err != nil {
		return nil, err
	}
	base, err := c.base(ctx)
	if err != nil {
		return nil, err
	}
	srv, err := url.Parse(c.Server)
	if err != nil {
		return nil, err
	}
	next := fmt.Sprintf("%scollections/%s/%s/versions/?limit=100", base, url.PathEscape(namespace), url.PathEscape(name))
	var out []VersionSummary
	for pages := 0; next != ""; pages++ {
		if pages >= maxPages {
			return nil, fmt.Errorf("%s.%s: more than %d pages of versions from %s, giving up", namespace, name, maxPages, c.Server)
		}
		var page struct {
			Links struct {
				Next *string `json:"next"`
			} `json:"links"`
			Data []struct {
				Version         string `json:"version"`
				RequiresAnsible string `json:"requires_ansible"`
			} `json:"data"`
		}
		if err := c.getJSON(ctx, next, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Data {
			out = append(out, VersionSummary{Version: d.Version, RequiresAnsible: d.RequiresAnsible})
		}
		next = ""
		if page.Links.Next != nil && *page.Links.Next != "" {
			ref, err := url.Parse(*page.Links.Next)
			if err != nil {
				return nil, err
			}
			// links.next is a path; resolve it against the server's scheme and host.
			next = (&url.URL{Scheme: srv.Scheme, Host: srv.Host, Path: ref.Path, RawQuery: ref.RawQuery}).String()
		}
	}
	return out, nil
}

// GetVersion returns the detail of one collection version.
func (c *Client) GetVersion(ctx context.Context, namespace, name, version string) (*VersionDetail, error) {
	if err := CheckName(namespace + "." + name); err != nil {
		return nil, err
	}
	base, err := c.base(ctx)
	if err != nil {
		return nil, err
	}
	var d struct {
		Version         string `json:"version"`
		RequiresAnsible string `json:"requires_ansible"`
		DownloadURL     string `json:"download_url"`
		Artifact        struct {
			SHA256 string `json:"sha256"`
		} `json:"artifact"`
		Metadata struct {
			Dependencies map[string]string `json:"dependencies"`
		} `json:"metadata"`
	}
	u := fmt.Sprintf("%scollections/%s/%s/versions/%s/", base, url.PathEscape(namespace), url.PathEscape(name), url.PathEscape(version))
	if err := c.getJSON(ctx, u, &d); err != nil {
		return nil, err
	}
	return &VersionDetail{
		Namespace: namespace, Name: name, Version: d.Version,
		RequiresAnsible: d.RequiresAnsible, DownloadURL: d.DownloadURL,
		SHA256: d.Artifact.SHA256, Dependencies: d.Metadata.Dependencies,
	}, nil
}

// Download fetches the collection tarball at url to dest and verifies its
// SHA-256, skipping the download when dest already has it.
func (c *Client) Download(ctx context.Context, url, sha256sum, dest string) error {
	if err := c.fetch().Download(ctx, url, sha256sum, dest); err != nil {
		return fmt.Errorf("downloading %s: %w", url, c.explain(err))
	}
	return nil
}

// Search returns one bounded page of collection names. The version shown
// by Galaxy may be incompatible with the project, so adding still resolves
// the normal way.
func (c *Client) Search(ctx context.Context, query string) ([]string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("enter a keyword")
	}
	base, err := c.base(ctx)
	if err != nil {
		return nil, err
	}
	u := base + "plugin/ansible/search/collection-versions/?limit=50&is_highest=true&is_deprecated=false&keywords=" + url.QueryEscape(query)
	var page struct {
		Data []struct {
			Collection struct{ Namespace, Name string } `json:"collection_version"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, u, &page); err != nil {
		return nil, err
	}
	var matches, other []string
	for _, item := range page.Data {
		name := item.Collection.Namespace + "." + item.Collection.Name
		if CheckName(name) != nil {
			continue
		}
		if strings.Contains(name, strings.ToLower(query)) {
			matches = append(matches, name)
		} else {
			other = append(other, name)
		}
	}
	slices.Sort(matches)
	slices.Sort(other)
	return slices.Compact(append(matches, other...)), nil
}
