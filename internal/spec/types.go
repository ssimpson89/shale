// Package spec models shale.yml and parses it strictly.
package spec

// File is a parsed shale.yml. Project keys sit directly on File; every other
// top-level key is a definition key shared by all variants (Shared).
type File struct {
	Schema string `yaml:"schema"`
	// Image is the image name without a tag, for example
	// ghcr.io/example/my-ee. Version is the tag, bumped by hand.
	Image     string   `yaml:"image"`
	Version   string   `yaml:"version"`
	Platforms []string `yaml:"platforms"`

	Shared   Definition          `yaml:",inline"`
	Variants map[string]*Variant `yaml:"variants"`

	// VariantOrder lists variant names as written; empty when there is no
	// variants key.
	VariantOrder []string `yaml:"-"`
}

// Exclusions remove shared requirements before applying a variant's own
// definition. Dependencies and built-in packages are still resolved normally.
type Exclusions struct {
	Collections []string `yaml:"collections"`
	Python      []string `yaml:"python"`
	System      []string `yaml:"system"`
}

// Variant describes one named image.
type Variant struct {
	Exclude    Exclusions `yaml:"exclude,omitempty"`
	Definition `yaml:",inline"`
}

// Definition holds the keys that can appear at the top level (shared) and
// under a variant. Pointer fields distinguish "unset" from zero for merging.
type Definition struct {
	Base          *Base                    `yaml:"base"`
	AnsibleCore   string                   `yaml:"ansible_core"`
	AnsibleRunner string                   `yaml:"ansible_runner"`
	Python        *Python                  `yaml:"python"`
	Collections   map[string]CollectionReq `yaml:"collections"`
	Galaxy        *Galaxy                  `yaml:"galaxy"`
	System        *System                  `yaml:"system"`
	Receptor      *Receptor                `yaml:"receptor"`
	CopyFrom      []CopyFrom               `yaml:"copy_from"`
	Files         []FileEntry              `yaml:"files"`
	User          *User                    `yaml:"user"`
	Env           map[string]string        `yaml:"env"`
	Labels        map[string]string        `yaml:"labels"`
	Options       *Options                 `yaml:"options"`
	Steps         []Step                   `yaml:"steps"`
	Test          *Test                    `yaml:"test"`
}

type Base struct {
	Image  string `yaml:"image"`
	Update *bool  `yaml:"update"`
}

type Python struct {
	// Index is the simple-API URL Python packages come from.
	Index       string            `yaml:"index"`
	Interpreter *Interpreter      `yaml:"interpreter"`
	Version     string            `yaml:"version"`
	Packages    map[string]string `yaml:"packages"`
	Exclude     []string          `yaml:"exclude"`
	BuildEnv    map[string]string `yaml:"build_env"`
}

type Interpreter struct {
	Package      string `yaml:"package"`
	Path         string `yaml:"path"`
	DevelPackage string `yaml:"devel_package"`
	SetDefault   *bool  `yaml:"set_default"`
}

// CollectionReq is a collection's version range and optional Galaxy source.
// It is written either as a string or as {version, source}.
type CollectionReq struct {
	Version string `yaml:"version"`
	Source  string `yaml:"source"`
}

type Galaxy struct {
	Servers []GalaxyServer `yaml:"servers"`
	Strip   []string       `yaml:"strip"`
}

type GalaxyServer struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
	// DownloadHosts are other hosts the server's downloads may come from,
	// such as a CDN; the token is never sent to them.
	DownloadHosts []string `yaml:"download_hosts" json:"download_hosts,omitempty"`
}

type System struct {
	Repos        map[string]Repo `yaml:"repos"`
	Runtime      []SystemPkg     `yaml:"runtime"`
	Compile      []string        `yaml:"compile"`
	Exclude      []string        `yaml:"exclude"`
	CryptoPolicy string          `yaml:"crypto_policy"`
}

type Repo struct {
	File    string `yaml:"file"`
	Package string `yaml:"package"`
	Enabled *bool  `yaml:"enabled"`
}

// SystemPkg is an rpm, written either as a name or as {name, repo}.
type SystemPkg struct {
	Name string `yaml:"name"`
	Repo string `yaml:"repo"`
}

type Receptor struct {
	Version string `yaml:"version"`
	Image   string `yaml:"image"`
}

type CopyFrom struct {
	Image string `yaml:"image"`
	Src   string `yaml:"src"`
	Dest  string `yaml:"dest"`
}

type FileEntry struct {
	Src     string `yaml:"src"`
	Content string `yaml:"content"`
	Link    string `yaml:"link"`
	Dest    string `yaml:"dest"`
	Mode    string `yaml:"mode"`
}

type User struct {
	Name string `yaml:"name"`
	UID  *int   `yaml:"uid"`
	Home string `yaml:"home"`
}

type Options struct {
	Workdir                string `yaml:"workdir"`
	RelaxPasswdPermissions *bool  `yaml:"relax_passwd_permissions"`
}

// Step is an extra build command. Run is written as one command or a list.
type Step struct {
	ID  string   `yaml:"id"`
	At  string   `yaml:"at"`
	Run RunList  `yaml:"run"`
	Raw []string `yaml:"raw"`
}

// RunList is a step's commands, written as one command or a list.
type RunList []string

type Test struct {
	Commands []string `yaml:"commands"`
}

// DefaultIndex is python.index when shale.yml does not set it.
const DefaultIndex = "https://pypi.org/simple"
