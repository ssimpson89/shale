package app

import (
	"context"
	"strings"
	"testing"

	"github.com/ssimpson89/shale/internal/lock"
)

func TestHeldListsWhatTheRangesKeepOut(t *testing.T) {
	ws := open(t, editYML)
	cols := func(general string) []lock.CollectionLock {
		return []lock.CollectionLock{{Name: "ansible.posix", Version: "2.2.2"}, {Name: "community.general", Version: general}}
	}
	ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{
		"default": {AnsibleCore: "2.20.1", Collections: cols("13.4.0")},
		"legacy":  {AnsibleCore: "2.16.14", Collections: cols("11.4.9")},
	}}
	g := fakeGalaxy{
		"ansible.posix": {{Version: "2.2.2", RequiresAnsible: ">=2.16"}},
		"community.general": {
			{Version: "13.4.0", RequiresAnsible: ">=2.18"},
			{Version: "11.4.10", RequiresAnsible: ">=2.16"},
			{Version: "11.4.9", RequiresAnsible: ">=2.16"},
		},
	}
	got, err := Held(context.Background(), ws, testSettings(g), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "legacy: ansible-core 2.20.1 available; shale.yml allows >=2.16.14,<2.17\n" +
		"legacy: community.general 11.4.10 available; shale.yml pins 11.4.9"
	if strings.Join(got, "\n") != want {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
	if got, _ = Held(context.Background(), ws, testSettings(g), []string{"ansible.posix"}); len(got) != 0 {
		t.Errorf("names limit it: %v", got)
	}
}
