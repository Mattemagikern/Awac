package github

import "testing"

func TestParseRef(t *testing.T) {
	good := map[string]string{
		"o/r#1":                               "o/r#1",
		" o/r#12 ":                            "o/r#12",
		"github.com/o/r/issues/22":            "o/r#22",
		"https://github.com/o/r/pull/3":       "o/r#3",
		"https://github.com/o/r/pull/3/files": "o/r#3",
		"https://github.com/o/r/pull/3#x":     "o/r#3",
	}
	for in, want := range good {
		r, err := ParseRef(in)
		if err != nil || r.String() != want {
			t.Errorf("%q: got %v, %v; want %s", in, r, err, want)
		}
	}
	bad := []string{"", "nope", "o#1", "o/r#x", "o/r#0", "a/b/c#1", "https://gitlab.com/o/r/pull/1", "https://github.com/o/r/commit/abc", "https://github.com/o/r"}
	for _, in := range bad {
		if _, err := ParseRef(in); err == nil {
			t.Errorf("%q should fail", in)
		}
	}
	if k := (Ref{Repo: "O/R", Number: 1}).Key(); k != "o/r#1" {
		t.Errorf("key %q", k)
	}
}
