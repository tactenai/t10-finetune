// Package sales holds the Kuaidan Rocket sales domain used to prepare synthetic training data
// for the capture extractor: company packs, the fixed intents and risk tiers, synthetic worlds
// with an append-only ledger, as-of snapshots, extraction labels and their checks.
//
// It does not depend on the curation store or the harness; those packages adapt it.
package sales

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Pack is a company's methodology, vocabulary and processes (PRD §3.2.4). Tiers and intents
// are not pack settings: they are fixed in code (Intents).
type Pack struct {
	ID           string            `yaml:"id" json:"id"`
	Version      int               `yaml:"version" json:"version"`
	Name         string            `yaml:"name,omitempty" json:"name,omitempty"`
	Vocabulary   map[string]string `yaml:"vocabulary" json:"vocabulary"`
	AgentVoice   string            `yaml:"agent_voice,omitempty" json:"agent_voice,omitempty"`
	Stages       []Stage           `yaml:"stages" json:"stages"`
	Roles        []Role            `yaml:"roles" json:"roles"`
	PersonFields []PersonField     `yaml:"person_fields" json:"person_fields"`
	Dimensions   []Dimension       `yaml:"dimensions" json:"dimensions"`
	Markers      []Marker          `yaml:"markers" json:"markers"`
	// EvidenceGrades are the grades a marker criterion's evidence can carry (C74111: 自述, 佐证).
	EvidenceGrades []IDLabel `yaml:"evidence_grades,omitempty" json:"evidence_grades,omitempty"`
	ActionTypes    []string  `yaml:"action_types" json:"action_types"`
	// Products and Competitors feed the synthetic world generator (not part of PRD §3.2.4).
	Products    []string `yaml:"products,omitempty" json:"products,omitempty"`
	Competitors []string `yaml:"competitors,omitempty" json:"competitors,omitempty"`
}

// IDLabel is an id with a label.
type IDLabel struct {
	ID    string `yaml:"id" json:"id"`
	Label string `yaml:"label" json:"label"`
}

// Stage is a deal lifecycle stage.
type Stage struct {
	ID        string `yaml:"id" json:"id"`
	Label     string `yaml:"label" json:"label"`
	EnteredBy string `yaml:"entered_by,omitempty" json:"entered_by,omitempty"` // "event": only a StageEvent enters it
	Exit      bool   `yaml:"exit,omitempty" json:"exit,omitempty"`             // parked, lost: reachable from any stage
}

// Role is a decision-chain role a stakeholder holds per deal (C74111: ADUR).
type Role struct {
	ID    string `yaml:"id" json:"id"`
	Label string `yaml:"label" json:"label"`
}

// PersonField is a field of the person profile (C74111: FORM).
type PersonField struct {
	ID                  string `yaml:"id" json:"id"`
	Label               string `yaml:"label" json:"label"`
	Sensitive           bool   `yaml:"sensitive,omitempty" json:"sensitive,omitempty"`
	ExcludeFromTraining bool   `yaml:"exclude_from_training,omitempty" json:"exclude_from_training,omitempty"`
}

// Dimension is one scored dimension with its rubric.
type Dimension struct {
	ID     string `yaml:"id" json:"id"`
	Label  string `yaml:"label" json:"label"`
	Group  string `yaml:"group" json:"group"`
	Points int    `yaml:"points" json:"points"`
	Rubric Rubric `yaml:"rubric" json:"rubric"`
}

// Rubric says when a dimension is half or fully known. The extractor and the rules engine
// read the same text.
type Rubric struct {
	Half string `yaml:"half" json:"half"`
	Full string `yaml:"full" json:"full"`
}

// Marker is a relationship marker lit by meeting enough criteria (C74111: + and ☆).
type Marker struct {
	ID       string      `yaml:"id" json:"id"`
	Label    string      `yaml:"label" json:"label"`
	Needs    int         `yaml:"needs" json:"needs"`
	Criteria []Criterion `yaml:"criteria" json:"criteria"`
}

// Criterion is one marker criterion.
type Criterion struct {
	ID                  string `yaml:"id" json:"id"`
	Label               string `yaml:"label" json:"label"`
	ExcludeFromTraining bool   `yaml:"exclude_from_training,omitempty" json:"exclude_from_training,omitempty"`
}

// PackError is a pack that cannot be used.
type PackError struct {
	Path     string
	Problems []string
}

func (e *PackError) Error() string {
	return fmt.Sprintf("pack %s: %s", e.Path, strings.Join(e.Problems, "; "))
}

// LoadPack reads and validates a pack file (a top-level `pack:` mapping).
func LoadPack(path string) (*Pack, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParsePack(path, b)
}

// ParsePack parses and validates pack YAML. name is used in errors.
func ParsePack(name string, b []byte) (*Pack, error) {
	var raw map[string]map[string]any
	if err := yaml.Unmarshal(b, &raw); err != nil {
		return nil, &PackError{name, []string{err.Error()}}
	}
	if _, ok := raw["pack"]; !ok {
		return nil, &PackError{name, []string{"no top-level `pack:` mapping"}}
	}
	for _, k := range []string{"tiers", "tier", "intents"} {
		if _, ok := raw["pack"][k]; ok {
			return nil, &PackError{name, []string{fmt.Sprintf("`%s` is not a pack setting: the intents and their risk tiers are fixed for every company (see `ft sales intents`)", k)}}
		}
	}
	var doc struct {
		Pack Pack `yaml:"pack"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, &PackError{name, []string{err.Error()}}
	}
	p := &doc.Pack
	if probs := p.validate(); len(probs) > 0 {
		return nil, &PackError{name, probs}
	}
	return p, nil
}

func (p *Pack) validate() []string {
	var out []string
	missing := func(section string, empty bool) {
		if empty {
			out = append(out, "missing section "+section)
		}
	}
	missing("id", strings.TrimSpace(p.ID) == "")
	missing("version", p.Version <= 0)
	missing("vocabulary", len(p.Vocabulary) == 0)
	missing("stages", len(p.Stages) == 0)
	missing("roles", len(p.Roles) == 0)
	missing("person_fields", len(p.PersonFields) == 0)
	missing("dimensions", len(p.Dimensions) == 0)
	missing("markers", len(p.Markers) == 0)
	missing("action_types", len(p.ActionTypes) == 0)
	dup := func(section string, ids []string) {
		seen := map[string]bool{}
		for _, id := range ids {
			switch {
			case strings.TrimSpace(id) == "":
				out = append(out, fmt.Sprintf("%s: an entry has no id", section))
			case seen[id]:
				out = append(out, fmt.Sprintf("%s: duplicate id %s", section, id))
			}
			seen[id] = true
		}
	}
	var ids []string
	for _, s := range p.Stages {
		ids = append(ids, s.ID)
	}
	dup("stages", ids)
	ids = nil
	for _, r := range p.Roles {
		ids = append(ids, r.ID)
	}
	dup("roles", ids)
	ids = nil
	for _, f := range p.PersonFields {
		ids = append(ids, f.ID)
	}
	dup("person_fields", ids)
	ids = nil
	for _, d := range p.Dimensions {
		ids = append(ids, d.ID)
		if d.Rubric.Half == "" || d.Rubric.Full == "" {
			out = append(out, fmt.Sprintf("dimensions: %s needs a rubric with half and full", d.ID))
		}
	}
	dup("dimensions", ids)
	ids = nil
	var crit []string
	for _, m := range p.Markers {
		ids = append(ids, m.ID)
		if m.Needs <= 0 || m.Needs > len(m.Criteria) {
			out = append(out, fmt.Sprintf("markers: %s needs between 1 and %d criteria", m.ID, len(m.Criteria)))
		}
		for _, c := range m.Criteria {
			crit = append(crit, c.ID)
		}
	}
	dup("markers", ids)
	dup("criteria", crit)
	dup("action_types", p.ActionTypes)
	ids = nil
	for _, g := range p.EvidenceGrades {
		ids = append(ids, g.ID)
	}
	dup("evidence_grades", ids)
	return out
}

// Ref is "<id>@<version>", how records and tool sets name a pack version.
func (p *Pack) Ref() string { return fmt.Sprintf("%s@%d", p.ID, p.Version) }

// Hash is the pack's content hash: the canonical JSON of the parsed pack, so comments and
// formatting don't change it but any setting does.
func (p *Pack) Hash() string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:16]
}

// Criterion returns a marker criterion by id.
func (p *Pack) Criterion(id string) (Criterion, bool) {
	for _, m := range p.Markers {
		for _, c := range m.Criteria {
			if c.ID == id {
				return c, true
			}
		}
	}
	return Criterion{}, false
}

// PersonField returns a person field by id.
func (p *Pack) PersonField(id string) (PersonField, bool) {
	for _, f := range p.PersonFields {
		if f.ID == id {
			return f, true
		}
	}
	return PersonField{}, false
}

// Dimension returns a dimension by id.
func (p *Pack) Dimension(id string) (Dimension, bool) {
	for _, d := range p.Dimensions {
		if d.ID == id {
			return d, true
		}
	}
	return Dimension{}, false
}

// RoleLabel returns a role's label (or the id).
func (p *Pack) RoleLabel(id string) string {
	for _, r := range p.Roles {
		if r.ID == id {
			return r.Label
		}
	}
	return id
}

// StageLabel returns a stage's label (or the id).
func (p *Pack) StageLabel(id string) string {
	for _, s := range p.Stages {
		if s.ID == id {
			return s.Label
		}
	}
	return id
}

// Summary is what `ft sales pack check` reports.
func (p *Pack) Summary() string {
	crit := 0
	for _, m := range p.Markers {
		crit += len(m.Criteria)
	}
	return fmt.Sprintf("pack %s version %d (hash %s): %d stages, %d roles, %d person fields, %d dimensions, %d markers (%d criteria), %d action types",
		p.ID, p.Version, p.Hash(), len(p.Stages), len(p.Roles), len(p.PersonFields), len(p.Dimensions), len(p.Markers), crit, len(p.ActionTypes))
}

// Excluded lists the criteria and person fields held out of training data.
func (p *Pack) Excluded() []string {
	var out []string
	for _, m := range p.Markers {
		for _, c := range m.Criteria {
			if c.ExcludeFromTraining {
				out = append(out, c.ID+" "+c.Label)
			}
		}
	}
	for _, f := range p.PersonFields {
		if f.ExcludeFromTraining {
			out = append(out, f.ID+" "+f.Label)
		}
	}
	return out
}

// LoadPacks reads every *.yaml pack in dir, keyed by pack id.
func LoadPacks(dir string) (map[string]*Pack, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	out := map[string]*Pack{}
	for _, path := range paths {
		p, err := LoadPack(path)
		if err != nil {
			return nil, err
		}
		if prev, ok := out[p.ID]; ok {
			return nil, fmt.Errorf("%s: pack id %s is also defined (version %d) in another file", path, p.ID, prev.Version)
		}
		out[p.ID] = p
	}
	return out, nil
}
