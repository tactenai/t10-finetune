package sales

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// GoldItem is one evaluation example for a pack version: everything needed to rebuild the
// extractor's context through the sandbox (world, as_of, scope) and the expected answer.
type GoldItem struct {
	ID          string             `json:"id"`
	Pack        string             `json:"pack"`
	PackVersion int                `json:"pack_version"`
	World       string             `json:"world"`
	AsOf        string             `json:"as_of"` // = recorded_at, RFC 3339
	Scope       Scope              `json:"scope"`
	Utterance   string             `json:"utterance"`
	RecordedAt  string             `json:"recorded_at"`
	Expected    Label              `json:"expected"`
	Ambiguous   []AmbiguousMention `json:"ambiguous,omitempty"`
	Dates       map[string]string  `json:"dates,omitempty"`
	Source      string             `json:"source,omitempty"` // the approved record it came from, or "expert"
}

// GoldFileName is data/gold/<pack>-<version>.jsonl.
func GoldFileName(pack string, version int) string { return fmt.Sprintf("%s-%d.jsonl", pack, version) }

// EvalFileName is the matching contamination set: data/gold/<pack>-<version>.eval.jsonl.
func EvalFileName(pack string, version int) string {
	return fmt.Sprintf("%s-%d.eval.jsonl", pack, version)
}

// EncodeGold writes items sorted by id, one per line, so an export is deterministic.
func EncodeGold(items []GoldItem) []byte {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	var b bytes.Buffer
	for _, it := range items {
		line, _ := json.Marshal(it)
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// EncodeEvalSet writes gold utterances as an evaluation set for the contamination check
// ({"id", "messages"} lines, one user turn each).
func EncodeEvalSet(items []GoldItem) []byte {
	var b bytes.Buffer
	for _, it := range items {
		line, _ := json.Marshal(map[string]any{"id": it.ID, "messages": []map[string]string{{"role": "user", "content": it.Utterance}}})
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// LoadGold reads a gold file.
func LoadGold(path string) ([]GoldItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []GoldItem
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for line := 1; sc.Scan(); line++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var it GoldItem
		if err := json.Unmarshal(sc.Bytes(), &it); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if it.ID == "" {
			it.ID = fmt.Sprintf("line-%d", line)
		}
		out = append(out, it)
	}
	return out, sc.Err()
}

// CheckGoldItem runs the label checks on a gold item against its world snapshot.
func CheckGoldItem(p *Pack, w *World, it GoldItem) []Problem {
	if it.Pack != p.ID || it.PackVersion != p.Version {
		return []Problem{{Flag: FlagPackID, Mutation: -1, Detail: fmt.Sprintf("item is for %s@%d, the pack is %s", it.Pack, it.PackVersion, p.Ref())}}
	}
	if it.World != w.ID {
		return []Problem{{Flag: FlagUnknownEntity, Mutation: -1, Detail: fmt.Sprintf("item refers to world %s, not %s", it.World, w.ID)}}
	}
	at, err := time.Parse(time.RFC3339, it.RecordedAt)
	if err != nil {
		return []Problem{{Flag: FlagWrongDate, Mutation: -1, Detail: "recorded_at: " + err.Error()}}
	}
	asOf := at
	if it.AsOf != "" {
		if asOf, err = time.Parse(time.RFC3339, it.AsOf); err != nil {
			return []Problem{{Flag: FlagWrongDate, Mutation: -1, Detail: "as_of: " + err.Error()}}
		}
	}
	exp := &Expected{Label: it.Expected, Ambiguous: it.Ambiguous, Dates: it.Dates}
	return CheckLabel(CheckInput{Pack: p, Snapshot: TakeSnapshot(w, asOf), Utterance: it.Utterance, RecordedAt: at, Args: it.Expected.Args(), Expected: exp})
}
