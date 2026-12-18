package spec

import (
	"errors"
	"strings"
	"testing"
)

func TestWithLinesFindsKeysItemsAndDottedNames(t *testing.T) {
	data := []byte(`schema: shale/v1
base: {image: x}
collections:
  community.general: "1"
steps:
  - id: a
    run: [x]
  - id: b
    at: nowhere
    run: [x]
variants:
  legacy:
    collections:
      community.general: "2"
`)
	cases := map[string]int{
		"schema":                        1,
		"collections.community.general": 4,
		"steps[1].at":                   9,
		"steps[0]":                      6,
		"variants.legacy.collections.community.general": 14,
		"variants.legacy.base.image":                    12, // missing: the nearest ancestor present
		"nothing.here":                                  1,
	}
	for path, want := range cases {
		fs := WithLines(data, []Finding{{Path: path, Message: "m"}})
		if fs[0].Line != want {
			t.Errorf("%s: line %d, want %d", path, fs[0].Line, want)
		}
	}
}

func TestValidationErrorText(t *testing.T) {
	var err error = &ValidationError{Findings: []Finding{
		{Path: "collections.posix", Message: `"posix" needs a namespace`, Line: 12},
		{Path: "schema", Message: "bad"},
	}}
	want := "shale.yml has 2 problems:\n  shale.yml:12: collections.posix: \"posix\" needs a namespace\n  shale.yml: schema: bad"
	if err.Error() != want {
		t.Errorf("got %q", err)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || strings.Count(err.Error(), "\n") != 2 {
		t.Error("errors.As")
	}
}
