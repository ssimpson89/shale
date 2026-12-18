package engine

import (
	"context"
	"testing"
)

// TestHasAndSave checks each engine's command for shale push and how it reads
// "no such image".
func TestHasAndSave(t *testing.T) {
	const img = "localhost:5000/ee:1"
	tests := []struct {
		name, script string
		engine       func(bin string) Engine
		has          bool
		save         string
	}{
		{"docker there", `[ "$1" = image ] && echo abc`, func(b string) Engine { return &dockerEngine{binary: b} }, true, "save -o /f " + img},
		{"docker missing", `exit 0`, func(b string) Engine { return &dockerEngine{binary: b} }, false, ""},
		{"podman there", `exit 0`, func(b string) Engine { return &podmanEngine{binary: b} }, true, "save --format docker-archive -o /f " + img},
		{"podman missing", `[ "$1" = image ] && exit 1; exit 0`, func(b string) Engine { return &podmanEngine{binary: b} }, false, ""},
		{"buildah there", `[ "$1" = images ] && echo abc`, func(b string) Engine { return &buildahEngine{binary: b} }, true, "push --quiet " + img + " docker-archive:/f"},
		{"buildah missing", `exit 0`, func(b string) Engine { return &buildahEngine{binary: b} }, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv := t.TempDir() + "/argv"
			e := tt.engine(fakeBin(t, "eng", `[ "$1" = image ] || [ "$1" = images ] || { echo "$*" > `+argv+`; exit 0; }
`+tt.script+"\n"))
			has, err := e.Has(context.Background(), img)
			if err != nil || has != tt.has {
				t.Fatalf("Has = %v, %v; want %v", has, err, tt.has)
			}
			if tt.save == "" {
				return
			}
			if err := e.Save(context.Background(), img, "/f"); err != nil {
				t.Fatal(err)
			}
			if got := readArgv(t, argv); len(got) != 1 || got[0] != tt.save {
				t.Errorf("save ran %q, want %q", got, tt.save)
			}
		})
	}
	if _, err := (&podmanEngine{binary: fakeBin(t, "podman", "echo broken >&2; exit 125\n")}).Has(context.Background(), img); err == nil {
		t.Error("podman exit 125 is not an error")
	}
}
