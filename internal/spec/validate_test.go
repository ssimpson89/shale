package spec

import (
	"cmp"
	"strings"
	"testing"
)

const validBase = "base: {image: x}\nansible_core: \">=2.20\"\n"

func hasErrorAt(fs []Finding, path string) bool {
	for _, f := range fs {
		if f.Path == path {
			return true
		}
	}
	return false
}

func TestValidateFindings(t *testing.T) {
	rows := []struct{ name, yml, path string }{
		{"schema", "schema: shale/v2\n" + validBase, "schema"},
		{"image with tag", "schema: shale/v1\nimage: ghcr.io/a/b:1.0\n" + validBase, "image"},
		{"image upper case", "schema: shale/v1\nimage: ghcr.io/A/b\n" + validBase, "image"},
		{"version", "schema: shale/v1\nversion: \"-1\"\n" + validBase, "version"},
		{"version with plus", "schema: shale/v1\nversion: 1.0+b\n" + validBase, "version"},
		{"variant name", "schema: shale/v1\n" + validBase + "variants:\n  Old: {}\n", "variants.Old"},
		{"missing base image", "schema: shale/v1\nansible_core: \">=2.20\"\nvariants:\n  x: {}\n", "variants.x.base.image"},
		{"step at", "schema: shale/v1\n" + validBase + "steps:\n  - {id: a, at: later, run: x}\n", "steps[0].at"},
		{"src and content", "schema: shale/v1\n" + validBase + "files:\n  - {src: a, content: b, dest: /a}\n", "files[0]"},
		{"relative dest", "schema: shale/v1\n" + validBase + "files:\n  - {content: b, dest: a}\n", "files[0].dest"},
		{"bad mode", "schema: shale/v1\n" + validBase + "files:\n  - {content: b, dest: /a, mode: \"644x\"}\n", "files[0].mode"},
		{"collection key", "schema: shale/v1\n" + validBase + "collections:\n  posix: \"1\"\n", "collections.posix"},
		{"duplicate step id", "schema: shale/v1\n" + validBase + "steps:\n  - {id: a, run: x}\n  - {id: a, run: y}\n", "steps[1].id"},
		{"runtime repo", "schema: shale/v1\n" + validBase + "system:\n  runtime:\n    - {name: x, repo: missing}\n", "system.runtime[0].repo"},
		{"duplicate platform", "schema: shale/v1\n" + validBase + "platforms: [linux/amd64, linux/amd64]\n", "platforms[1]"},
		{"duplicate file", "schema: shale/v1\n" + validBase + "files: [{content: a, dest: /a}, {content: b, dest: /a}]\n", "files[1].dest"},
		{"duplicate copy", "schema: shale/v1\n" + validBase + "copy_from: [{image: x, src: /a, dest: /a}, {image: y, src: /b, dest: /a}]\n", "copy_from[1].dest"},
		{"duplicate package", "schema: shale/v1\n" + validBase + "system: {runtime: [rsync, {name: rsync}]}\n", "system.runtime[1]"},
		{"missing package", "schema: shale/v1\n" + validBase + "system: {runtime: [{}]}\n", "system.runtime[0]"},
		{"Python patch version", "schema: shale/v1\n" + validBase + "python: {version: 3.11.4}\n", "python.version"},
		{"duplicate server", "schema: shale/v1\n" + validBase + "galaxy: {servers: [{name: hub, url: https://one/}, {name: hub, url: https://two/}]}\n", "galaxy.servers[1].name"},
		{"missing server name", "schema: shale/v1\n" + validBase + "galaxy: {servers: [{url: https://hub/}]}\n", "galaxy.servers[0].name"},
		{"missing server url", "schema: shale/v1\n" + validBase + "galaxy: {servers: [{name: hub}]}\n", "galaxy.servers[0].url"},
		{"server credentials", "schema: shale/v1\n" + validBase + "galaxy: {servers: [{name: hub, url: https://u:p@hub.example/}]}\n", "galaxy.servers[0].url"},
		{"platform", "schema: shale/v1\n" + validBase + "platforms: [linux/s390x]\n", "platforms[0]"},
		{"download host", "schema: shale/v1\n" + validBase + "galaxy:\n  servers:\n    - {name: hub, url: \"https://hub.example/api/\", download_hosts: [\"https://cdn.example\"]}\n", "galaxy.servers[0].download_hosts[0]"},
		{"index scheme", "schema: shale/v1\n" + validBase + "python:\n  index: ftp://mirror.example/simple\n", "python.index"},
		{"index credentials", "schema: shale/v1\n" + validBase + "python:\n  index: https://u:p@mirror.example/simple\n", "python.index"},
		{"variant index", "schema: shale/v1\n" + validBase + "variants:\n  x:\n    python: {index: mirror.example}\n", "variants.x.python.index"},
		{"exclude regex", "schema: shale/v1\n" + validBase + "python:\n  exclude: [\"~(unclosed\"]\n", "python.exclude[0]"},
		{"src absolute", "schema: shale/v1\n" + validBase + "files:\n  - {src: /etc/passwd, dest: /a}\n", "files[0].src"},
		{"src dotdot", "schema: shale/v1\n" + validBase + "files:\n  - {src: ../x, dest: /a}\n", "files[0].src"},
		{"src dotdot inside", "schema: shale/v1\n" + validBase + "files:\n  - {src: a/../../x, dest: /a}\n", "files[0].src"},
		{"repo file dotdot", "schema: shale/v1\n" + validBase + "system:\n  repos:\n    r: {file: ../r.repo}\n", "system.repos.r.file"},
		{"run comment", "schema: shale/v1\n" + validBase + "steps:\n  - {id: a, run: [\"echo hi # note\"]}\n", "steps[0].run[0]"},
		{"run trailing backslash", "schema: shale/v1\n" + validBase + "steps:\n  - {id: a, run: [\"echo hi \\\\\"]}\n", "steps[0].run[0]"},
		{"run trailing ampersand", "schema: shale/v1\n" + validBase + "steps:\n  - {id: a, run: [\"sleep 1 &\"]}\n", "steps[0].run[0]"},
		{"run several lines", "schema: shale/v1\n" + validBase + "steps:\n  - id: a\n    run: [\"echo a\\necho b\"]\n", "steps[0].run[0]"},
		{"bad range", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \"not a range\"\n", "collections.a.b"},
		{"bad range operator", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \">>1\"\n", "collections.a.b"},
		{"range never matches", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \">=14,<13\"\n", "collections.a.b"},
		{"range equal exclusive", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \">=13,<13\"\n", "collections.a.b"},
		{"ruby range", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \"~> 13\"\n", "collections.a.b"},
		{"wildcard range", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \"2.x\"\n", "collections.a.b"},
		{"caret range", "schema: shale/v1\n" + validBase + "collections:\n  a.b: \"^2.0\"\n", "collections.a.b"},
		{"python range never matches", "schema: shale/v1\n" + validBase + "python:\n  packages:\n    boto3: \">=2,<1\"\n", "python.packages.boto3"},
		{"python range syntax", "schema: shale/v1\n" + validBase + "python:\n  packages:\n    boto3: \"~> 1\"\n", "python.packages.boto3"},
		{"core range never matches", "schema: shale/v1\nbase: {image: x}\nansible_core: \">=2.20,<2.17\"\n", "ansible_core"},
		{"receptor pin", "schema: shale/v1\n" + validBase + "receptor: {version: 1.6.8}\npython:\n  packages:\n    receptorctl: \"==1.6.7\"\n", "receptor.version"},
		{"relative workdir", "schema: shale/v1\n" + validBase + "options: {workdir: home}\n", "options.workdir"},
		{"relative interpreter", "schema: shale/v1\n" + validBase + "python:\n  interpreter: {path: python3}\n", "python.interpreter.path"},
		{"env name", "schema: shale/v1\n" + validBase + "env:\n  \"A B\": x\n", "env"},
		{"label newline", "schema: shale/v1\n" + validBase + "labels:\n  a: \"x\\ny\"\n", "labels.a"},
		{"repo name", "schema: shale/v1\n" + validBase + "system:\n  repos:\n    \"a b\": {package: x}\n", "system.repos.a b"},
		{"package starts with dash", "schema: shale/v1\n" + validBase + "system:\n  compile: [\"-y\"]\n", "system.compile[0]"},
		{"url as source", "schema: shale/v1\n" + validBase + "collections:\n  a.b: {version: \"1\", source: \"https://hub.example.com/api/\"}\n", "collections.a.b.source"},
		{"dest with space", "schema: shale/v1\n" + validBase + "files:\n  - {content: b, dest: \"/etc/my app.conf\"}\n", "files[0].dest"},
		{"dest with dollar", "schema: shale/v1\n" + validBase + "files:\n  - {content: b, dest: /etc/$HOME/x}\n", "files[0].dest"},
		{"link with quote", "schema: shale/v1\n" + validBase + "files:\n  - {link: \"/a'b\", dest: /x}\n", "files[0].link"},
		{"copy_from src with space", "schema: shale/v1\n" + validBase + "copy_from:\n  - {image: x, src: \"/a b\", dest: /c}\n", "copy_from[0].src"},
		{"copy_from dest with newline", "schema: shale/v1\n" + validBase + "copy_from:\n  - {image: x, src: /a, dest: \"/c\\nRUN id\"}\n", "copy_from[0].dest"},
		{"workdir with newline", "schema: shale/v1\n" + validBase + "options: {workdir: \"/run ner\\nRUN echo hi\"}\n", "options.workdir"},
		{"home with space", "schema: shale/v1\n" + validBase + "user: {name: u, home: \"/my home\"}\n", "user.home"},
		{"relative home", "schema: shale/v1\n" + validBase + "user: {name: u, home: home}\n", "user.home"},
		{"interpreter path newline", "schema: shale/v1\n" + validBase + "python:\n  interpreter: {path: \"/usr/bin/python3\\nRUN id\"}\n", "python.interpreter.path"},
		{"runtime package", "schema: shale/v1\n" + validBase + "system:\n  runtime: [\"git; id\"]\n", "system.runtime[0]"},
		{"compile package", "schema: shale/v1\n" + validBase + "system:\n  compile: [\"gcc $(id)\"]\n", "system.compile[0]"},
		{"interpreter package", "schema: shale/v1\n" + validBase + "python:\n  interpreter: {package: \"python3 && id\"}\n", "python.interpreter.package"},
		{"repo package", "schema: shale/v1\n" + validBase + "system:\n  repos:\n    r: {package: \"epel; id\"}\n", "system.repos.r.package"},
		{"crypto policy", "schema: shale/v1\n" + validBase + "system: {crypto_policy: \"FIPS; id\"}\n", "system.crypto_policy"},
		{"repo with file and package", "schema: shale/v1\n" + validBase + "system:\n  repos:\n    r: {file: r.repo, package: epel}\n", "system.repos.r"},
		{"repo with neither", "schema: shale/v1\n" + validBase + "system:\n  repos:\n    r: {enabled: false}\n", "system.repos.r"},
		{"undefined source", "schema: shale/v1\n" + validBase + "collections:\n  a.b: {version: \"1\", source: hub}\n", "collections.a.b.source"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f, err := Parse([]byte(r.yml))
			if err != nil {
				t.Fatal(err)
			}
			fs := Validate(f)
			if !hasErrorAt(fs, r.path) {
				t.Errorf("no error at %q; findings: %+v", r.path, fs)
			}
		})
	}
}

func TestValidateExampleClean(t *testing.T) {
	f, err := ParseFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) != 0 {
		t.Errorf("findings: %+v", fs)
	}
	f, _ = Parse([]byte("schema: shale/v1\n" + validBase))
	if fs := Validate(f); len(fs) != 0 {
		t.Errorf("minimal file findings: %+v", fs)
	}
}

func TestValidateAcceptsGoodRangesAndSources(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\n" + validBase + "galaxy:\n  servers:\n    - {name: hub, url: \"https://hub.example.com/api/\"}\n    - {name: galaxy, url: \"https://galaxy.ansible.com/api/\"}\n" +
		"collections:\n  a.one: \"==1.0.0\"\n  a.two: \">=6.1.0,<7\"\n  a.three: \"\"\n  a.four: {version: \"1.0.0\", source: hub}\n" +
		"  a.five: {version: \"1.0.0\", source: galaxy}\n" +
		"files:\n  - {src: sub/dir/f.txt, dest: /a}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) > 0 {
		t.Fatalf("unexpected findings: %+v", fs)
	}
}

// A bad shared value is one finding at its own place, however many variants
// inherit it.
func TestValidateReportsSharedProblemOnce(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\n" + validBase + "options: {workdir: relative}\nsystem:\n  runtime:\n    - {name: git, repo: missing}\nvariants:\n  a: {}\n  b: {}\n  c: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, x := range Validate(f) {
		n[x.Path]++
	}
	if n["options.workdir"] != 1 || n["system.runtime[0].repo"] != 1 || len(n) != 2 {
		t.Errorf("findings by path: %v", n)
	}
}

func TestValidateAcceptsPlainValues(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nimage: registry.example.com:5000/team/my-ee\nversion: 1.0.0-rc1\n" + validBase + "options: {workdir: /runner}\nuser: {name: runner, home: /home/runner}\n" +
		"system:\n  crypto_policy: DEFAULT:SHA1\n  runtime: [git, python3.12, libxml2-devel, \"gcc-c++\"]\n  repos:\n    epel: {package: epel-release}\n    mine: {file: r.repo}\n" +
		"files:\n  - {link: ../lib/x, dest: /usr/local/bin/x}\ncopy_from:\n  - {image: x, src: /usr/bin/x, dest: /usr/bin/x}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) > 0 {
		t.Errorf("findings: %+v", fs)
	}
}

// A bare version means ==, in validation as in resolving.
func TestValidateBareVersionsAreExactPins(t *testing.T) {
	f, err := Parse([]byte("schema: shale/v1\nbase: {image: x}\nansible_core: 2.16.3\nansible_runner: 2.4.0\nreceptor: {version: 1.6.7}\npython:\n  packages:\n    receptorctl: 1.6.7\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fs := Validate(f); len(fs) > 0 {
		t.Errorf("findings: %+v", fs)
	}
}

// The Python version comes from python.version, the interpreter package or
// its path; when two of them say different things shale.yml is invalid.
func TestPythonVersionSources(t *testing.T) {
	base := "schema: shale/v1\nbase: {image: rockylinux/rockylinux:9}\nansible_core: \">=2.16\"\n"
	f, err := Parse([]byte(base + "python:\n  interpreter: {path: /usr/bin/python3.11}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := f.Merged("default"); r.Def.Python.Version != "3.11" {
		t.Errorf("version from path = %q", r.Def.Python.Version)
	}
	for _, y := range []string{
		"python:\n  version: \"3.9\"\n  interpreter: {path: /usr/bin/python3.11}\n",
		"python:\n  interpreter: {package: python3.12, path: /usr/bin/python3.11}\n",
	} {
		f, err := Parse([]byte(base + y))
		if err != nil {
			t.Fatal(err)
		}
		fs := Validate(f)
		if len(fs) != 1 || !strings.Contains(fs[0].Message, "make them agree") {
			t.Errorf("%s: %+v", y, fs)
		}
	}
}

// A bare full version is exact; a bare partial one is refused everywhere
// with what to write instead.
func TestBarePartialVersionsAreRefused(t *testing.T) {
	for y, path := range map[string]string{
		"ansible_core: \"2.20\"\n":                     "ansible_core",
		"ansible_runner: \"2\"\n":                      "ansible_runner",
		"collections:\n  ansible.posix: \"2.2\"\n":     "collections.ansible.posix",
		"collections:\n  ansible.posix: \">=2,2.2\"\n": "collections.ansible.posix",
	} {
		head := "schema: shale/v1\nbase: {image: x}\n"
		if path != "ansible_core" {
			head += "ansible_core: \">=2.20\"\n"
		}
		f, err := Parse([]byte(head + y))
		if err != nil {
			t.Fatal(err)
		}
		fs := Validate(f)
		if len(fs) != 1 || fs[0].Path != path || !strings.Contains(fs[0].Message, "is a partial version: write") {
			t.Errorf("%q: %+v", y, fs)
		}
	}
	if err := checkBare("2.20"); err == nil || err.Error() != `"2.20" is a partial version: write ">=2.20,<2.21" for any 2.20.x, or a full version such as "2.20.0" for exactly that one` {
		t.Errorf("message: %v", err)
	}
	for _, ok := range []string{"2.20.12", ">=2.20", "==2.20", "13.4.0", ""} {
		if err := cmp.Or(checkBare(ok), CheckCollectionRange(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}
