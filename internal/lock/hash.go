package lock

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/ssimpson89/shale/internal/spec"
)

// InputsHash digests the parts of a merged variant that change the lock.
// Files, labels, env, steps, test and user do not. The JSON encoding sorts
// map keys, so the digest is stable.
func InputsHash(r *spec.Merged) string {
	d := r.Def
	in := struct {
		Base          *spec.Base                    `json:"base"`
		AnsibleCore   string                        `json:"ansible_core"`
		AnsibleRunner string                        `json:"ansible_runner"`
		Python        *spec.Python                  `json:"python"`
		Collections   map[string]spec.CollectionReq `json:"collections"`
		Galaxy        *spec.Galaxy                  `json:"galaxy"`
		Runtime       []spec.SystemPkg              `json:"system_runtime"`
		Compile       []string                      `json:"system_compile"`
		Exclude       []string                      `json:"system_exclude"`
		Repos         map[string]spec.Repo          `json:"system_repos"`
		Receptor      *spec.Receptor                `json:"receptor"`
		CopyFrom      []spec.CopyFrom               `json:"copy_from"`
		Platforms     []string                      `json:"platforms"`
	}{
		Base: d.Base, AnsibleCore: d.AnsibleCore, AnsibleRunner: d.AnsibleRunner,
		Python: d.Python, Collections: d.Collections, Galaxy: d.Galaxy,
		Receptor: d.Receptor, CopyFrom: d.CopyFrom, Platforms: r.Platforms,
	}
	if d.System != nil {
		in.Runtime, in.Compile, in.Exclude, in.Repos = d.System.Runtime, d.System.Compile, d.System.Exclude, d.System.Repos
	}
	b, err := json.Marshal(in)
	if err != nil {
		panic(err) // plain data, cannot fail
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
