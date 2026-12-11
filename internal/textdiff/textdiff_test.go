package textdiff

import (
	"strings"
	"testing"
)

func rebuild(segs []Segment, skip Op) string {
	var b strings.Builder
	for _, s := range segs {
		if s.Op != skip {
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

func TestWordsRoundTrip(t *testing.T) {
	cases := [][2]string{
		{"Refunds take 14 days.", "Refunds take up to 14 business days."},
		{"", "new text"},
		{"old text", ""},
		{"same", "same"},
		{"a b c d", "a x c y"},
	}
	for _, c := range cases {
		d := Words(c[0], c[1])
		if got := rebuild(d, Insert); got != c[0] {
			t.Errorf("old side %q != %q", got, c[0])
		}
		if got := rebuild(d, Delete); got != c[1] {
			t.Errorf("new side %q != %q", got, c[1])
		}
	}
}

func TestWordsMinimal(t *testing.T) {
	d := Words("Refunds take 14 days.", "Refunds take up to 14 days.")
	var ins []string
	for _, s := range d {
		if s.Op == Delete {
			t.Fatalf("unexpected delete %q", s.Text)
		}
		if s.Op == Insert {
			ins = append(ins, s.Text)
		}
	}
	if strings.Join(ins, "") != "up to " {
		t.Fatalf("inserted %q", ins)
	}
	if Changed(Words("x", "x")) || !Changed(d) {
		t.Fatal("Changed wrong")
	}
}
