package datasets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/workspace"
	"time"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
	"t10-finetune/internal/scan"
)

// Record is the canonical, provider-neutral training record.
type Record struct {
	ID       string             `json:"id"`
	Messages []curation.Message `json:"messages"`
	// ToolSet is the hash of a session's tool definitions (in the version's tool_sets.json).
	ToolSet  string   `json:"tool_set,omitempty"`
	Metadata Metadata `json:"metadata"`
}

// IsSession reports whether the record is an agent session.
func (r Record) IsSession() bool { return r.ToolSet != "" || curation.IsSession(r.Messages) }

// Metadata ties a record back to the curation store.
type Metadata struct {
	RevisionID int64               `json:"revision_id"`
	Category   string              `json:"category,omitempty"`
	Provenance curation.Provenance `json:"provenance"`
}

// Split names.
const (
	Train = "train"
	Val   = "val"
	Test  = "test"
)

// Splits lists split names in file order.
var Splits = []string{Train, Val, Test}

// Ratios are split fractions. They must sum to 1.
type Ratios struct {
	Train float64 `json:"train" yaml:"train"`
	Val   float64 `json:"val" yaml:"val"`
	Test  float64 `json:"test" yaml:"test"`
}

// DefaultRatios is 80/10/10.
var DefaultRatios = Ratios{Train: 0.8, Val: 0.1, Test: 0.1}

// SplitOf assigns a record to a split from its id and the seed alone, so a record's split
// never changes when other records are added or removed.
func SplitOf(id string, seed int64, r Ratios) string {
	h := sha256.New()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(seed))
	h.Write(b[:])
	h.Write([]byte(id))
	sum := h.Sum(nil)
	u := float64(binary.LittleEndian.Uint64(sum[:8])>>11) / float64(1<<53) // uniform in [0,1)
	switch {
	case u < r.Train:
		return Train
	case u < r.Train+r.Val:
		return Val
	}
	return Test
}

// Manifest describes a built dataset version. Everything except CreatedAt is covered by
// the version hash.
type Manifest struct {
	Version string `json:"version"`
	// Project is the project the dataset was built in (empty for versions built before
	// projects, which belong to the project they sit in).
	Project   string            `json:"project,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	Seed      int64             `json:"seed"`
	Ratios    Ratios            `json:"ratios"`
	Counts    map[string]int    `json:"counts"`
	Excluded  map[string]int    `json:"excluded"` // records left out, by reason
	Revisions map[string]int64  `json:"revisions"`
	Leaks     []Leak            `json:"leaks,omitempty"`
	Files     map[string]string `json:"files"`
	// Rounds counts records per self-training round they came from (each record's round is
	// also in its provenance).
	Rounds map[string]int `json:"rounds,omitempty"`
}

// Leak is the same content in two different splits.
type Leak struct {
	A, B           string
	SplitA, SplitB string
}

// Version is a built dataset on disk.
type Version struct {
	Dir      string
	Manifest Manifest
}

// BuildOptions configures a build.
type BuildOptions struct {
	OutDir string // default data/canonical
	// Project is recorded in the manifest.
	Project string
	// Check decides whether an approved record may be trained on: it returns a reason to
	// leave the record out (an expected case, such as a record kept for evaluation), or an
	// error to refuse the build (a mistake); the build fails naming every refused record.
	Check func(r *curation.Record) (leaveOut string, err error)
	// Strict fails the build instead of silently leaving out an approved record that
	// overlaps evaluation data.
	Strict bool
	Seed   int64
	Ratios Ratios
}

// Build snapshots the current revision of every approved, non-contaminated, non-duplicate
// record into data/canonical/<hash>/. The same approved revisions and seed always give the
// same hash, and a built version never changes afterwards.
func Build(ctx context.Context, s *curation.Store, o BuildOptions) (*Version, error) {
	if o.OutDir == "" {
		o.OutDir = artifacts.Datasets.Rel()
	}
	if o.Ratios == (Ratios{}) {
		o.Ratios = DefaultRatios
	}
	if sum := o.Ratios.Train + o.Ratios.Val + o.Ratios.Test; sum < 0.999 || sum > 1.001 {
		return nil, fmt.Errorf("split ratios sum to %.3f, want 1", sum)
	}
	all, err := s.List(ctx, curation.Filter{})
	if err != nil {
		return nil, err
	}
	excluded := map[string]int{}
	var recs []Record
	var refused []string
	toolSets := map[string][]curation.ToolDef{}
	for _, r := range all {
		if r.State != curation.StateApproved {
			excluded["state:"+string(r.State)]++
			continue
		}
		st, err := quality.Status(ctx, s, r)
		if err != nil {
			return nil, err
		}
		if o.Check != nil {
			out, err := o.Check(r)
			if err != nil {
				refused = append(refused, fmt.Sprintf("%s: %v", r.ID, err))
				continue
			}
			if out != "" {
				excluded[out]++
				continue
			}
		}
		if st.Contaminated {
			if o.Strict {
				refused = append(refused, fmt.Sprintf("%s overlaps evaluation data (%s)", r.ID, strings.Join(st.Flags, ", ")))
				continue
			}
			excluded["contaminated"]++
			continue
		}
		if r.DuplicateOf != "" {
			excluded["duplicate"]++
			continue
		}
		recs = append(recs, Record{ID: r.ID, Messages: r.Messages, ToolSet: r.ToolSet, Metadata: Metadata{RevisionID: r.RevisionID, Category: r.Category, Provenance: r.Provenance}})
		if r.ToolSet != "" && toolSets[r.ToolSet] == nil {
			ts, err := s.ToolSet(ctx, r.ToolSet)
			if err != nil {
				return nil, err
			}
			toolSets[r.ToolSet] = ts.Tools
		}
	}
	if len(refused) > 0 {
		return nil, &RefusedError{Records: refused}
	}
	if len(recs) == 0 {
		return nil, errors.New("no approved records to build from")
	}

	sort.Slice(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })

	bySplit := map[string]*bytes.Buffer{Train: {}, Val: {}, Test: {}}
	m := Manifest{Project: o.Project, Seed: o.Seed, Ratios: o.Ratios, Counts: map[string]int{}, Excluded: excluded, Revisions: map[string]int64{}, Files: map[string]string{}}
	split := map[string]string{}
	for _, r := range recs {
		sp := SplitOf(r.ID, o.Seed, o.Ratios)
		split[r.ID] = sp
		line, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		bySplit[sp].Write(append(line, '\n'))
		m.Counts[sp]++
		m.Revisions[r.ID] = r.Metadata.RevisionID
		if rd := r.Metadata.Provenance.Round; rd != "" {
			if m.Rounds == nil {
				m.Rounds = map[string]int{}
			}
			m.Rounds[rd]++
		}
	}
	m.Leaks = findLeaks(recs, split)

	h := sha256.New()
	fmt.Fprintf(h, "seed=%d ratios=%v\n", o.Seed, o.Ratios)
	for _, sp := range Splits {
		fmt.Fprintf(h, "--%s--\n", sp)
		h.Write(bySplit[sp].Bytes())
	}
	m.Version = hex.EncodeToString(h.Sum(nil))[:16]
	dir := filepath.Join(o.OutDir, m.Version)
	if existing, err := Load(dir); err == nil {
		if err := workspace.CheckProject("dataset", existing.Manifest.Version, existing.Manifest.Project, o.Project); err != nil {
			return nil, err
		}
		return existing, nil // identical content already built; never rewrite it
	}
	if err := os.MkdirAll(o.OutDir, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(o.OutDir, ".build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, sp := range Splits {
		name := sp + ".jsonl"
		if err := WriteInto(tmp, name, bySplit[sp].Bytes()); err != nil {
			return nil, err
		}
		m.Files[sp] = name
	}
	if len(toolSets) > 0 {
		// Tool sets are content-addressed and referenced by hash in the records, so they are
		// covered by the version hash without being part of it.
		tb, _ := json.MarshalIndent(toolSets, "", "  ")
		if err := WriteInto(tmp, ToolSetsFile, tb); err != nil {
			return nil, err
		}
	}
	m.CreatedAt = time.Now().UTC()
	mb, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, "manifest.json"), mb, 0o444); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return nil, err
	}
	// Files are read-only; the directory is renamed into place atomically, so a reader
	// never sees a half-written version.
	if err := os.Rename(tmp, dir); err != nil {
		return nil, err
	}
	return &Version{Dir: dir, Manifest: m}, nil
}

func findLeaks(recs []Record, split map[string]string) []Leak {
	seen := map[string]string{}
	var out []Leak
	for _, r := range recs {
		key := quality.ExactKey(userText(r.Messages))
		if prev, ok := seen[key]; ok && split[prev] != split[r.ID] {
			out = append(out, Leak{A: prev, B: r.ID, SplitA: split[prev], SplitB: split[r.ID]})
			continue
		}
		if _, ok := seen[key]; !ok {
			seen[key] = r.ID
		}
	}
	return out
}

func userText(msgs []curation.Message) string {
	var parts []string
	for _, m := range msgs {
		if m.Role == "user" {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n")
}

// Load opens a built version directory.
func Load(dir string) (*Version, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	v := &Version{Dir: dir}
	if err := json.Unmarshal(b, &v.Manifest); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return v, nil
}

// Resolve finds a version by hash, unique prefix, or "latest" (the most recently built)
// under root.
func Resolve(root, version string) (*Version, error) {
	if v, err := Load(filepath.Join(root, version)); err == nil {
		return v, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	if version == "latest" {
		var best *Version
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if v, err := Load(filepath.Join(root, e.Name())); err == nil && (best == nil || v.Manifest.CreatedAt.After(best.Manifest.CreatedAt)) {
				best = v
			}
		}
		if best == nil {
			return nil, fmt.Errorf("no dataset versions in %s; run `ft data build`", root)
		}
		return best, nil
	}
	var match []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), version) && !strings.HasPrefix(e.Name(), ".") {
			match = append(match, e.Name())
		}
	}
	switch len(match) {
	case 0:
		return nil, fmt.Errorf("no dataset version %q in %s", version, root)
	case 1:
		return Load(filepath.Join(root, match[0]))
	}
	return nil, fmt.Errorf("version prefix %q is ambiguous: %s", version, strings.Join(match, ", "))
}

// ToolSetsFile holds, in a version directory, the tool definitions its sessions use.
const ToolSetsFile = "tool_sets.json"

// ToolSets returns the tool definitions of the version's sessions, by tool-set hash.
func (v *Version) ToolSets() (map[string][]curation.ToolDef, error) {
	out := map[string][]curation.ToolDef{}
	b, err := os.ReadFile(filepath.Join(v.Dir, ToolSetsFile))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b, &out)
}

// Records reads one split.
func (v *Version) Records(split string) ([]Record, error) {
	f, err := os.Open(filepath.Join(v.Dir, split+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for line := 1; sc.Scan(); line++ {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s.jsonl:%d: %w", split, line, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// TokenCounter counts tokens for a target model.
type TokenCounter interface {
	Count(text string) int
}

// CharEstimator approximates tokens as characters / CharsPerToken (default 4). It is the
// default because exact tokenizers for open-weight models are not available in Go; plug in
// an exact counter per base model when limits are tight.
type CharEstimator struct{ CharsPerToken float64 }

// Count implements TokenCounter.
func (c CharEstimator) Count(s string) int {
	cpt := c.CharsPerToken
	if cpt <= 0 {
		cpt = 4
	}
	return int(float64(len([]rune(s)))/cpt + 0.999)
}

// perMessageOverhead approximates chat-template tokens around each message.
const perMessageOverhead = 4

// Issue is a validation problem.
type Issue struct {
	Split    string `json:"split"`
	RecordID string `json:"record_id"`
	Problem  string `json:"problem"`
}

// ValidateOptions configures Validate.
type ValidateOptions struct {
	MaxTokens int // 0 = no limit
	Counter   TokenCounter
}

// Validate checks every record locally before anything is uploaded: canonical shape
// (a user turn, ending with an assistant answer, known roles, no empty content), unique ids,
// token length, and content leaking across splits.
func (v *Version) Validate(o ValidateOptions) ([]Issue, error) {
	if o.Counter == nil {
		o.Counter = CharEstimator{}
	}
	var issues []Issue
	seen := map[string]string{}
	for _, sp := range Splits {
		recs, err := v.Records(sp)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if r.ID == "" {
				issues = append(issues, Issue{sp, "", "record has no id"})
			} else if prev, dup := seen[r.ID]; dup {
				issues = append(issues, Issue{sp, r.ID, "duplicate id (also in " + prev + ")"})
			}
			seen[r.ID] = sp
			if err := curation.ValidateMessages(r.Messages); err != nil {
				issues = append(issues, Issue{sp, r.ID, err.Error()})
				continue
			}
			hasUser := false
			for _, m := range r.Messages {
				if m.Role == "user" {
					hasUser = true
				}
			}
			if !hasUser {
				issues = append(issues, Issue{sp, r.ID, "no user message"})
			}
			if r.Messages[len(r.Messages)-1].Role != "assistant" {
				issues = append(issues, Issue{sp, r.ID, "does not end with an assistant answer"})
			}
			if o.MaxTokens > 0 {
				n := 0
				for _, m := range r.Messages {
					n += o.Counter.Count(m.Content) + perMessageOverhead
				}
				if n > o.MaxTokens {
					issues = append(issues, Issue{sp, r.ID, fmt.Sprintf("about %d tokens, over the %d limit", n, o.MaxTokens)})
				}
			}
		}
	}
	for _, l := range v.Manifest.Leaks {
		issues = append(issues, Issue{l.SplitB, l.B, fmt.Sprintf("same content as %s in %s (cross-split leak)", l.A, l.SplitA)})
	}
	return issues, nil
}

// Finding is sensitive content found before upload.
type Finding struct {
	Split    string         `json:"split"`
	RecordID string         `json:"record_id"`
	Matches  []scan.Finding `json:"matches"`
}

// ErrSensitive blocks an upload until the user confirms or removes the content.
var ErrSensitive = errors.New("dataset contains likely secrets or personal data")

// ScanForUpload checks the splits that would be uploaded (train and val) for secrets and
// personal data.
func (v *Version) ScanForUpload() ([]Finding, error) {
	var out []Finding
	for _, sp := range []string{Train, Val} {
		recs, err := v.Records(sp)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			if f := scan.Text(curation.AllText(r.Messages)); len(f) > 0 {
				out = append(out, Finding{Split: sp, RecordID: r.ID, Matches: f})
			}
		}
	}
	return out, nil
}

// CheckUpload returns ErrSensitive (with the findings) unless allow is set.
func (v *Version) CheckUpload(allow bool) ([]Finding, error) {
	f, err := v.ScanForUpload()
	if err != nil {
		return nil, err
	}
	if len(f) > 0 && !allow {
		return f, fmt.Errorf("%w in %d records (first: %s %s); remove it, or confirm with --allow-sensitive", ErrSensitive, len(f), f[0].RecordID, f[0].Matches[0].Name)
	}
	return f, nil
}

// Verify recomputes the version hash from the split files and fails if it differs from the
// directory name (the files were changed or moved incompletely).
func (v *Version) Verify() error {
	m := v.Manifest
	h := sha256.New()
	fmt.Fprintf(h, "seed=%d ratios=%v\n", m.Seed, m.Ratios)
	for _, sp := range Splits {
		fmt.Fprintf(h, "--%s--\n", sp)
		name := m.Files[sp]
		if name == "" {
			name = sp + ".jsonl"
		}
		b, err := os.ReadFile(filepath.Join(v.Dir, name))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		h.Write(b)
	}
	if got := hex.EncodeToString(h.Sum(nil))[:16]; got != m.Version || filepath.Base(v.Dir) != m.Version {
		return fmt.Errorf("dataset %s: content hash %s does not match", v.Dir, got)
	}
	return nil
}

// List returns the dataset versions under root, oldest first.
func List(root string) ([]*Version, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Version
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if v, err := Load(filepath.Join(root, e.Name())); err == nil {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.CreatedAt.Before(out[j].Manifest.CreatedAt) })
	return out, nil
}

// RefusedError is a build that would include records that may not be trained on.
type RefusedError struct{ Records []string }

func (e *RefusedError) Error() string {
	return fmt.Sprintf("build refused: %d approved records may not be trained on:\n  %s", len(e.Records), strings.Join(e.Records, "\n  "))
}

// ErrFrozen is returned for a write into a built dataset version.
var ErrFrozen = errors.New("dataset version is frozen")

// WriteInto writes a file into a dataset folder that isn't built yet. A folder with a
// manifest is a frozen version, and its files never change.
func WriteInto(dir, name string, data []byte) error {
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		return fmt.Errorf("%w: %s (%s); build a new version instead", ErrFrozen, filepath.Base(dir), name)
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o444)
}
