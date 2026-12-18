// Package pypi reads a Python package index through its simple API (PEP 691
// JSON, or PEP 503 HTML from a mirror that serves no JSON) and checks wheel
// tags.
package pypi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/ssimpson89/shale/internal/fetch"
)

// Client reads one simple-API index, for example https://pypi.org/simple.
// Token, when set, is sent as HTTP Basic auth to the index's scheme and host
// only (see Credentials).
type Client struct {
	Index, Token string

	once  sync.Once
	f     *fetch.Client
	pages sync.Map // normalised name -> []File, so a project is read once per run
}

// Credentials splits a token into the user and password shale sends: "user:secret"
// as written, and a bare token with the user __token__.
func Credentials(token string) (user, password string) {
	if u, p, ok := strings.Cut(token, ":"); ok {
		return u, p
	}
	return "__token__", token
}

func (c *Client) fetch() *fetch.Client {
	c.once.Do(func() {
		c.f = &fetch.Client{}
		if c.Token != "" {
			u, p := Credentials(c.Token)
			c.f.Auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p))
			c.f.AuthURL = c.Index
		}
	})
	return c.f
}

// File is one distribution file of a project.
type File struct {
	Filename, URL, SHA256, RequiresPython string
	Yanked                                bool
}

// accept asks for PEP 691 JSON and takes PEP 503 HTML, as pip and uv do.
const accept = "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.01"

// Files returns every file of a project that has a SHA-256. A project is
// read from the index once per Client.
func (c *Client) Files(ctx context.Context, name string) ([]File, error) {
	if v, ok := c.pages.Load(NormalizeName(name)); ok {
		return v.([]File), nil
	}
	u := strings.TrimRight(c.Index, "/") + "/" + url.PathEscape(NormalizeName(name)) + "/"
	p, err := c.fetch().Page(ctx, u, accept)
	switch {
	case errors.Is(err, fetch.ErrNotFound):
		return nil, fmt.Errorf("%s not found on %s", name, c.Index)
	case errors.Is(err, fetch.ErrUnavailable):
		return nil, fmt.Errorf("%s unavailable; shale.lock unchanged, retry later: %w", c.Index, err)
	case err != nil:
		return nil, err
	}
	var files []File
	if mt, _, _ := mime.ParseMediaType(p.ContentType); strings.HasSuffix(mt, "+json") {
		if files, err = parseJSON(p.Body); err != nil {
			return nil, fmt.Errorf("GET %s: %w", u, err)
		}
	} else {
		files = parseHTML(p.Body)
	}
	out := files[:0]
	for _, f := range files {
		ref, err := url.Parse(f.URL)
		if err != nil || f.SHA256 == "" {
			continue
		}
		ref = p.URL.ResolveReference(ref)
		ref.Fragment = ""
		f.URL = ref.String()
		out = append(out, f)
	}
	c.pages.Store(NormalizeName(name), out)
	return out, nil
}

func parseJSON(b []byte) ([]File, error) {
	var d struct {
		Files []struct {
			Filename       string            `json:"filename"`
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython string            `json:"requires-python"`
			Yanked         any               `json:"yanked"` // false, or true or a reason
		} `json:"files"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	var out []File
	for _, f := range d.Files {
		out = append(out, File{f.Filename, f.URL, f.Hashes["sha256"], f.RequiresPython, f.Yanked != nil && f.Yanked != false})
	}
	return out, nil
}

var (
	anchorRE = regexp.MustCompile(`(?is)<a\s([^>]*)>(.*?)</a>`)
	attrRE   = regexp.MustCompile(`([A-Za-z-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
)

// parseHTML reads a PEP 503 project page: one anchor per file, the SHA-256
// in the link's fragment.
func parseHTML(b []byte) []File {
	var out []File
	for _, a := range anchorRE.FindAllSubmatch(b, -1) {
		attrs := map[string]string{}
		for _, m := range attrRE.FindAllSubmatch(a[1], -1) {
			attrs[strings.ToLower(string(m[1]))] = html.UnescapeString(string(m[2]) + string(m[3]) + string(m[4]))
		}
		href, ok := attrs["href"]
		if !ok {
			continue
		}
		f := File{Filename: strings.TrimSpace(html.UnescapeString(string(a[2]))), URL: href, RequiresPython: attrs["data-requires-python"]}
		_, f.Yanked = attrs["data-yanked"]
		if _, frag, ok := strings.Cut(href, "#"); ok {
			if h, ok := strings.CutPrefix(frag, "sha256="); ok {
				f.SHA256 = h
			}
		}
		out = append(out, f)
	}
	return out
}

// Download fetches f to dest and checks its SHA-256. The token goes only to
// the index's own host, so files a CDN serves are fetched without it.
func (c *Client) Download(ctx context.Context, f File, dest string) error {
	return c.fetch().Download(ctx, f.URL, f.SHA256, dest)
}

// Release is one released version and the Requires-Python its files
// declare ("" when none does).
type Release struct{ Version, RequiresPython string }

// Releases returns every release of a project that has a file not yanked,
// sorted lexically by version so the result is stable. Callers order by PEP
// 440.
func (c *Client) Releases(ctx context.Context, name string) ([]Release, error) {
	files, err := c.Files(ctx, name)
	if err != nil {
		return nil, err
	}
	need := map[string]string{}
	for _, f := range files {
		v := Version(f.Filename, name)
		if v == "" || f.Yanked {
			continue
		}
		if need[v] == "" {
			need[v] = f.RequiresPython
		}
	}
	out := make([]Release, 0, len(need))
	for v, rp := range need {
		out = append(out, Release{v, rp})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// IsWheel says whether filename is a wheel.
func IsWheel(filename string) bool { return strings.HasSuffix(filename, ".whl") }

// IsSdist says whether filename is a source distribution.
func IsSdist(filename string) bool {
	return strings.HasSuffix(filename, ".tar.gz") || strings.HasSuffix(filename, ".zip")
}

// Version is the version in a wheel or sdist file name of project name, or
// "" when filename is neither or names another project.
func Version(filename, name string) string {
	if stem, ok := strings.CutSuffix(filename, ".whl"); ok {
		parts := strings.Split(stem, "-")
		if len(parts) >= 5 && NormalizeName(parts[0]) == NormalizeName(name) {
			return parts[1]
		}
		return ""
	}
	stem, ok := strings.CutSuffix(filename, ".tar.gz")
	if !ok {
		if stem, ok = strings.CutSuffix(filename, ".zip"); !ok {
			return ""
		}
	}
	// An sdist's project name may itself contain "-": try each one.
	for i := range len(stem) {
		if stem[i] == '-' && NormalizeName(stem[:i]) == NormalizeName(name) {
			return stem[i+1:]
		}
	}
	return ""
}

var nonName = regexp.MustCompile(`[-_.]+`)

// NormalizeName applies PEP 503 name normalisation.
func NormalizeName(name string) string {
	return strings.ToLower(nonName.ReplaceAllString(name, "-"))
}

// CachePath is where shale keeps a downloaded file: under its SHA-256, so a file
// is fetched once whatever project or build asks for it.
func CachePath(cacheDir, sha256hex, filename string) string {
	return filepath.Join(cacheDir, "python", sha256hex, filename)
}

// Fetch returns the path in cacheDir of project name's file filename, whose
// SHA-256 must be one of hashes ("sha256:<hex>"). A file already in the cache
// is used without asking the index; otherwise it is downloaded and checked.
func (c *Client) Fetch(ctx context.Context, cacheDir, name, filename string, hashes []string) (string, error) {
	for _, h := range hashes {
		hex := strings.TrimPrefix(h, "sha256:")
		p := CachePath(cacheDir, hex, filename)
		if got, err := fetch.FileHash(p); err == nil && got == hex {
			return p, nil
		}
	}
	files, err := c.Files(ctx, name)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Filename == filename && slices.Contains(hashes, "sha256:"+f.SHA256) {
			p := CachePath(cacheDir, f.SHA256, filename)
			return p, c.Download(ctx, f, p)
		}
	}
	return "", fmt.Errorf("%s with the hash in shale.lock is not on %s", filename, c.Index)
}
