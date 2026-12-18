package pep440

import "testing"

func mustParse(t *testing.T, s string) Version {
	t.Helper()
	v, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return v
}

func TestParseNormalises(t *testing.T) {
	if !mustParse(t, "2.20.0rc1").IsPrerelease() {
		t.Error("2.20.0rc1 should be a prerelease")
	}
	if mustParse(t, "2.20.0").IsPrerelease() {
		t.Error("2.20.0 should not be a prerelease")
	}
	if !mustParse(t, "1.0.dev3").IsPrerelease() {
		t.Error("1.0.dev3 should be a prerelease")
	}
	for _, s := range []string{"1.0+bar", "1.0+dev", "1.0+lower", "1.0+ubuntu.rev"} {
		v := mustParse(t, s)
		if v.IsPrerelease() || v.Compare(v) != 0 || v.Compare(mustParse(t, "1.0")) <= 0 {
			t.Errorf("%s misparsed as %s", s, v)
		}
	}
	if mustParse(t, "1.0.post1").Compare(mustParse(t, "1.0")) <= 0 {
		t.Error("1.0.post1 should be greater than 1.0")
	}
	if mustParse(t, "1!0.1").Compare(mustParse(t, "2.0")) <= 0 {
		t.Error("1!0.1 should be greater than 2.0")
	}
	norm := map[string]string{
		"V1.0-RC1":     "1.0rc1",
		"1.0alpha2":    "1.0a2",
		"1.0-1":        "1.0.post1",
		"1.0.0":        "1.0.0",
		"1.0+Ubuntu":   "1.0+ubuntu",
		"1.0_dev":      "1.0.dev0",
		"2.20.0rc1":    "2.20.0rc1",
		"1.0+bar":      "1.0+bar",
		"1.0+dev":      "1.0+dev",
		"1.0+ubuntu.r": "1.0+ubuntu.r",
		"1.0.post":     "1.0.post0",
		"1.0.dev":      "1.0.dev0",
		"1.0rc":        "1.0rc0",
		"1.0.post.dev": "1.0.post0.dev0",
	}
	for in, want := range norm {
		if got := mustParse(t, in).String(); got != want {
			t.Errorf("Parse(%q).String() = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "1..2", "1.0.*", "1.0rc"[:0] + "x1"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestCompareOrdering(t *testing.T) {
	// ascending order per PEP 440
	order := []string{"1.0.dev1", "1.0a1", "1.0a2.dev1", "1.0a2", "1.0b1", "1.0rc1", "1.0", "1.0+abc", "1.0+abc.5", "1.0.post1.dev1", "1.0.post1", "1.1.dev1", "1.1", "1!0.5"}
	for i := 0; i < len(order)-1; i++ {
		a, b := mustParse(t, order[i]), mustParse(t, order[i+1])
		if a.Compare(b) >= 0 || b.Compare(a) <= 0 {
			t.Errorf("expected %s < %s", order[i], order[i+1])
		}
	}
	if mustParse(t, "1.0").Compare(mustParse(t, "1.0.0")) != 0 {
		t.Error("1.0 should equal 1.0.0")
	}
}

func TestSpecifierContains(t *testing.T) {
	rows := []struct {
		spec string
		v    string
		want bool
	}{
		{">=2.16.14,<2.17", "2.16.14", true}, {">=2.16.14,<2.17", "2.17.0", false},
		{">=2.20.0,<2.21", "2.20.0rc1", false}, {"~=2.4", "2.9", true}, {"~=2.4", "3.0", false},
		{"==2.16.*", "2.16.3", true}, {"!=2.18.1", "2.18.1", false}, {"", "9.9", true},
		{">=2.15.0", "2.16.0", true}, {"==0.3.55", "0.3.55", true},
		{"~=2.4.1", "2.4.9", true}, {"~=2.4.1", "2.5.0", false}, {"~=2.4.1", "2.4.0", false},
		{"==2.16.*", "2.17.0", false}, {"!=2.16.*", "2.17.0", true},
		{"==1.0", "1.0.0", true}, {"==1.0", "1.0+local", true},
		{"<2.0", "2.0rc1", false}, {"<2.0", "1.9", true}, {"<=2.0", "2.0", true},
		{">1.0", "1.0.post1", false}, {">1.0", "1.0.1", true}, {">1.0", "1.0", false},
		{">=2.20.0rc1", "2.20.0rc2", true}, {">=2.0", "2.1.dev1", false},
		{" >= 2.0 , < 3 ", "2.5", true},
	}
	for _, r := range rows {
		s, err := ParseSpecifier(r.spec)
		if err != nil {
			t.Errorf("ParseSpecifier(%q): %v", r.spec, err)
			continue
		}
		if got := s.Contains(mustParse(t, r.v)); got != r.want {
			t.Errorf("%q contains %q = %v, want %v", r.spec, r.v, got, r.want)
		}
	}
}

func TestParseSpecifierErrors(t *testing.T) {
	for _, bad := range []string{">=", "=>2.0", "===2.0", "~=2", ">=2.0.*", "~=2.0.*", ">=2.0,", "<>1"} {
		if _, err := ParseSpecifier(bad); err == nil {
			t.Errorf("ParseSpecifier(%q) should fail", bad)
		}
	}
}

func TestNewest(t *testing.T) {
	s, _ := ParseSpecifier(">=2.20.0,<2.21")
	got, ok := Newest([]string{"2.20.7", "2.20.12", "2.20.9rc1", "2.21.0", "junk"}, s)
	if !ok || got != "2.20.12" {
		t.Errorf("Newest = %q, %v", got, ok)
	}
	if got, ok := Newest([]string{"1.0"}, s); ok {
		t.Errorf("expected none, got %q", got)
	}
}

func TestBareVersionIsExact(t *testing.T) {
	if got := WithOperator(" 2.16.3 "); got != "==2.16.3" {
		t.Errorf("WithOperator = %q", got)
	}
	if got := WithOperator(">=2.16"); got != ">=2.16" {
		t.Errorf("WithOperator = %q", got)
	}
	s, err := ParseSpecifier("2.16.3")
	if err != nil {
		t.Fatal(err)
	}
	v, _ := Parse("2.16.3")
	w, _ := Parse("2.16.4")
	if !s.Contains(v) || s.Contains(w) {
		t.Error("a bare version should mean ==")
	}
}

func TestSpecifierEmpty(t *testing.T) {
	for s, want := range map[string]bool{
		">=14,<13": true, ">=2.0,<2.0": true, "==2.0,>2.0": true, "==1.0,==2.0": true,
		">=2.16,<2.17": false, "==2.0": false, ">=1": false, "": false, "~=2.2,<3": false, "==2.*,<2": false,
	} {
		sp, err := ParseSpecifier(s)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if sp.Empty() != want {
			t.Errorf("%q: Empty() = %v", s, !want)
		}
	}
}
