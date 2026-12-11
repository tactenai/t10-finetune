// Package textdiff computes word-level differences between two texts for display.
package textdiff

import (
	"regexp"
	"strings"
)

// Op is a diff segment kind.
type Op int

const (
	Equal Op = iota
	Insert
	Delete
)

// Segment is a run of text with one Op.
type Segment struct {
	Op   Op
	Text string
}

var tokenRe = regexp.MustCompile(`\s+|[^\s]+`)

// Words diffs a and b by words (whitespace kept as its own tokens), so the joined Equal and
// Delete segments rebuild a and the joined Equal and Insert segments rebuild b.
func Words(a, b string) []Segment {
	x, y := tokenRe.FindAllString(a, -1), tokenRe.FindAllString(b, -1)
	// Trim common prefix and suffix to keep the LCS table small.
	p := 0
	for p < len(x) && p < len(y) && x[p] == y[p] {
		p++
	}
	s := 0
	for s < len(x)-p && s < len(y)-p && x[len(x)-1-s] == y[len(y)-1-s] {
		s++
	}
	var out []Segment
	add := func(op Op, t string) {
		if t == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].Op == op {
			out[n-1].Text += t
			return
		}
		out = append(out, Segment{op, t})
	}
	add(Equal, strings.Join(x[:p], ""))
	mx, my := x[p:len(x)-s], y[p:len(y)-s]
	if len(mx)*len(my) > 4_000_000 {
		// Too large for a table: show as a full replacement.
		add(Delete, strings.Join(mx, ""))
		add(Insert, strings.Join(my, ""))
	} else {
		lcs := make([][]int, len(mx)+1)
		for i := range lcs {
			lcs[i] = make([]int, len(my)+1)
		}
		for i := len(mx) - 1; i >= 0; i-- {
			for j := len(my) - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(mx) && j < len(my) {
			switch {
			case mx[i] == my[j]:
				add(Equal, mx[i])
				i, j = i+1, j+1
			case lcs[i+1][j] >= lcs[i][j+1]:
				add(Delete, mx[i])
				i++
			default:
				add(Insert, my[j])
				j++
			}
		}
		add(Delete, strings.Join(mx[i:], ""))
		add(Insert, strings.Join(my[j:], ""))
	}
	add(Equal, strings.Join(x[len(x)-s:], ""))
	return out
}

// Changed reports whether a diff has any insertions or deletions.
func Changed(segs []Segment) bool {
	for _, s := range segs {
		if s.Op != Equal {
			return true
		}
	}
	return false
}
