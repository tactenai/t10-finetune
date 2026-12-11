package artifacts

import (
	"path/filepath"
	"testing"
)

func TestLocalKeepsProjectLayout(t *testing.T) {
	d, _ := Local{}.Dir("x", "y", Datasets)
	if d != filepath.Join("data", "canonical") {
		t.Fatal(d)
	}
	d, _ = Local{Root: "/w/projects/sales"}.Dir("", "", Runs)
	if d != "/w/projects/sales/runs" {
		t.Fatal(d)
	}
}

func TestVolumeScopesAndRefusesEscapes(t *testing.T) {
	v := Volume{Root: "/var/lib/t10-tune"}
	d, err := v.Dir("ten_a", "sales", Registry)
	if err != nil || d != "/var/lib/t10-tune/ten_a/sales/registry" {
		t.Fatal(d, err)
	}
	for _, bad := range [][2]string{{"..", "sales"}, {"ten_a", "../ten_b"}, {"", "sales"}, {"ten_a", "a/b"}} {
		if _, err := v.Dir(bad[0], bad[1], Runs); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
