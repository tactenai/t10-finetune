package quality

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/fnv"
	"strings"
	"unicode"
)

// Normalize lowercases, drops punctuation and collapses whitespace, so texts that differ
// only in casing, spacing or punctuation compare equal.
func Normalize(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
			space = false
		case unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r):
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// ExactKey is a hash of the normalized text.
func ExactKey(s string) string {
	h := sha256.Sum256([]byte(Normalize(s)))
	return hex.EncodeToString(h[:16])
}

const (
	numHashes = 128
	bands     = 32
	rows      = numHashes / bands // 4 rows per band: pairs near 0.7+ similarity collide reliably
)

// Signature is a MinHash sketch of a text's shingles.
type Signature [numHashes]uint32

// shingles returns word 3-grams, or character 5-grams for short texts.
func shingles(norm string) []string {
	words := strings.Fields(norm)
	var out []string
	if len(words) >= 6 {
		for i := 0; i+3 <= len(words); i++ {
			out = append(out, strings.Join(words[i:i+3], " "))
		}
		return out
	}
	rs := []rune(norm)
	n := 5
	if hanShare(rs) > 0.5 {
		n = 2 // Chinese: a character carries about a word, so bigrams
	}
	if len(rs) <= n {
		return []string{norm}
	}
	for i := 0; i+n <= len(rs); i++ {
		out = append(out, string(rs[i:i+n]))
	}
	return out
}

// MinHash computes the signature of s (normalized internally).
func MinHash(s string) Signature {
	var sig Signature
	for i := range sig {
		sig[i] = ^uint32(0)
	}
	for _, sh := range shingles(Normalize(s)) {
		h := fnv.New64a()
		h.Write([]byte(sh))
		x := h.Sum64()
		a, b := uint32(x), uint32(x>>32)
		for i := range sig {
			// Double hashing gives numHashes independent-enough hash functions.
			v := a + uint32(i)*b + uint32(i*i)
			if v < sig[i] {
				sig[i] = v
			}
		}
	}
	return sig
}

// Similarity estimates the Jaccard similarity of the shingle sets behind two signatures.
func Similarity(a, b Signature) float64 {
	same := 0
	for i := range a {
		if a[i] == b[i] {
			same++
		}
	}
	return float64(same) / numHashes
}

// LSH indexes signatures by band so likely-similar pairs can be found without comparing
// every pair.
type LSH struct {
	buckets map[string][]int
	sigs    []Signature
}

// NewLSH returns an empty index.
func NewLSH() *LSH { return &LSH{buckets: map[string][]int{}} }

// Add indexes sig and returns its position.
func (l *LSH) Add(sig Signature) int {
	idx := len(l.sigs)
	l.sigs = append(l.sigs, sig)
	for _, k := range bandKeys(sig) {
		l.buckets[k] = append(l.buckets[k], idx)
	}
	return idx
}

// Candidates returns indexed positions sharing at least one band with sig.
func (l *LSH) Candidates(sig Signature) []int {
	seen := map[int]bool{}
	var out []int
	for _, k := range bandKeys(sig) {
		for _, i := range l.buckets[k] {
			if !seen[i] {
				seen[i] = true
				out = append(out, i)
			}
		}
	}
	return out
}

// Sig returns the signature at position i.
func (l *LSH) Sig(i int) Signature { return l.sigs[i] }

func bandKeys(sig Signature) []string {
	keys := make([]string, bands)
	buf := make([]byte, 4*rows+1)
	for b := 0; b < bands; b++ {
		buf[0] = byte(b)
		for r := 0; r < rows; r++ {
			binary.LittleEndian.PutUint32(buf[1+4*r:], sig[b*rows+r])
		}
		keys[b] = string(buf)
	}
	return keys
}

// hanShare is the share of Han characters in rs.
func hanShare(rs []rune) float64 {
	if len(rs) == 0 {
		return 0
	}
	n := 0
	for _, r := range rs {
		if unicode.Is(unicode.Han, r) {
			n++
		}
	}
	return float64(n) / float64(len(rs))
}
