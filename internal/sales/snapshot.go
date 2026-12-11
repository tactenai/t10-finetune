package sales

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Snapshot is a world's state as of a moment, rebuilt from ledger records recorded before
// it. Nothing recorded at or after AsOf appears.
type Snapshot struct {
	World       string       `json:"world"`
	Pack        string       `json:"pack"`
	PackVersion int          `json:"pack_version"`
	AsOf        time.Time    `json:"as_of"`
	Today       string       `json:"today"`
	Weekday     string       `json:"weekday"`
	Accounts    []Account    `json:"accounts"`
	People      []PersonView `json:"people"`
	Deals       []DealView   `json:"deals"`
	Records     []RecordView `json:"records"` // newest first
	Plan        []Task       `json:"plan"`    // next steps due today
}

// PersonView is a known stakeholder as of the snapshot.
type PersonView struct {
	ID        string            `json:"id"`
	AccountID string            `json:"account_id"`
	Account   string            `json:"account"`
	Name      string            `json:"name"`
	CallName  string            `json:"call_name"`
	Title     string            `json:"title"`
	Dept      string            `json:"dept"`
	Aliases   []string          `json:"aliases,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"` // person field id → fact
	Deals     map[string]string `json:"deals,omitempty"`  // deal id → role id
}

// DealView is a deal's state as of the snapshot.
type DealView struct {
	ID         string            `json:"id"`
	AccountID  string            `json:"account_id"`
	Account    string            `json:"account"`
	Name       string            `json:"name"`
	Product    string            `json:"product"`
	AmountWan  int               `json:"amount_wan"`
	Stage      string            `json:"stage"`
	Roles      map[string]string `json:"roles"`      // stakeholder id → role id (known people only)
	Dimensions map[string]string `json:"dimensions"` // dimension id → half/full (absent: unknown)
	NextSteps  []Task            `json:"next_steps"`
	Summary    string            `json:"summary"`
}

// Task is an open next step.
type Task struct {
	ID            string `json:"id"`
	DealID        string `json:"deal_id"`
	StakeholderID string `json:"stakeholder_id,omitempty"`
	What          string `json:"what"`
	Due           string `json:"due"`
}

// RecordView is a ledger record as the context shows it.
type RecordView struct {
	ID            string `json:"id"`
	RecordedAt    string `json:"recorded_at"`
	DealID        string `json:"deal_id,omitempty"`
	StakeholderID string `json:"stakeholder_id,omitempty"`
	Intent        string `json:"intent"`
	Note          string `json:"note"`
	Corrects      string `json:"corrects,omitempty"`
}

// TakeSnapshot replays the ledger up to asOf.
func TakeSnapshot(w *World, asOf time.Time) *Snapshot {
	s := &Snapshot{World: w.ID, Pack: w.Pack, PackVersion: w.PackVersion, AsOf: asOf.In(CST), Today: Day(asOf), Weekday: WeekdayName(asOf),
		Accounts: append([]Account{}, w.Accounts...)}
	var recs []LedgerRecord
	for _, r := range w.Ledger {
		if r.RecordedAt.Before(asOf) {
			recs = append(recs, r)
		}
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].RecordedAt.Before(recs[j].RecordedAt) })
	// A correction recorded before asOf moves the original's person facts to the right person.
	moved := map[string]string{}
	for _, r := range recs {
		if r.Corrects != "" {
			moved[r.Corrects] = r.StakeholderID
		}
	}
	people := map[string]*PersonView{}
	var order []string
	deals := map[string]*DealView{}
	for _, d := range w.Deals {
		deals[d.ID] = &DealView{ID: d.ID, AccountID: d.AccountID, Account: w.AccountName(d.AccountID), Name: d.Name, Product: d.Product,
			AmountWan: d.AmountWan, Roles: map[string]string{}, Dimensions: map[string]string{}}
	}
	tasks := map[string]*Task{}
	for _, r := range recs {
		for _, f := range r.Facts {
			sid := f.StakeholderID
			if to, ok := moved[r.ID]; ok && sid == r.StakeholderID && f.Kind != "person_added" {
				sid = to
			}
			switch f.Kind {
			case "person_added":
				p, ok := w.Person(f.StakeholderID)
				if !ok || people[p.ID] != nil {
					continue
				}
				people[p.ID] = &PersonView{ID: p.ID, AccountID: p.AccountID, Account: w.AccountName(p.AccountID), Name: p.FullName(),
					CallName: p.CallName(), Title: p.Title, Dept: p.Dept, Fields: map[string]string{}, Deals: map[string]string{}}
				order = append(order, p.ID)
			case "alias":
				if pv := people[sid]; pv != nil && !contains(pv.Aliases, f.Value) {
					pv.Aliases = append(pv.Aliases, f.Value)
				}
			case "role":
				if d := deals[f.DealID]; d != nil {
					d.Roles[sid] = f.Value
				}
				if pv := people[sid]; pv != nil {
					pv.Deals[f.DealID] = f.Value
				}
			case "dimension":
				if d := deals[f.DealID]; d != nil {
					d.Dimensions[f.Key] = f.Value
				}
			case "person_field":
				if pv := people[sid]; pv != nil {
					pv.Fields[f.Key] = f.Value
				}
			case "stage":
				if d := deals[f.DealID]; d != nil {
					d.Stage = f.Value
				}
			case "next_step":
				tasks[r.ID] = &Task{ID: r.ID, DealID: f.DealID, StakeholderID: sid, What: f.Value, Due: f.Due}
			case "task_done", "task_dropped":
				delete(tasks, f.Task)
			case "task_rescheduled":
				if t := tasks[f.Task]; t != nil {
					t.Due = f.Due
				}
			}
		}
	}
	for _, id := range order {
		s.People = append(s.People, *people[id])
	}
	for _, t := range tasks {
		if d := deals[t.DealID]; d != nil {
			d.NextSteps = append(d.NextSteps, *t)
		}
		if t.Due == s.Today {
			s.Plan = append(s.Plan, *t)
		}
	}
	sort.Slice(s.Plan, func(i, j int) bool { return s.Plan[i].ID < s.Plan[j].ID })
	for _, d := range w.Deals {
		dv := deals[d.ID]
		sort.Slice(dv.NextSteps, func(i, j int) bool {
			return dv.NextSteps[i].Due < dv.NextSteps[j].Due || dv.NextSteps[i].Due == dv.NextSteps[j].Due && dv.NextSteps[i].ID < dv.NextSteps[j].ID
		})
		dv.Summary = summarizeDeal(dv, recs, s)
		s.Deals = append(s.Deals, *dv)
	}
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		s.Records = append(s.Records, RecordView{ID: r.ID, RecordedAt: r.RecordedAt.In(CST).Format(time.RFC3339), DealID: r.DealID, StakeholderID: r.StakeholderID, Intent: r.Intent, Note: r.Note, Corrects: r.Corrects})
	}
	return s
}

// summarizeDeal is the templated deal summary (derived from the ledger, never a model).
func summarizeDeal(d *DealView, recs []LedgerRecord, s *Snapshot) string {
	var known []string
	for _, k := range sortedKeys(d.Dimensions) {
		known = append(known, k+":"+d.Dimensions[k])
	}
	n, last := 0, ""
	for _, r := range recs {
		if r.DealID == d.ID && r.Intent != "Import" {
			n++
			last = r.RecordedAt.In(CST).Format("01-02")
		}
	}
	sum := fmt.Sprintf("阶段 %s；记录 %d 条", orDash(d.Stage), n)
	if last != "" {
		sum += "，最近 " + last
	}
	if len(known) > 0 {
		sum += "；已知 " + strings.Join(known, " ")
	}
	if len(d.NextSteps) > 0 {
		sum += fmt.Sprintf("；待办 %d 项，最早 %s", len(d.NextSteps), d.NextSteps[0].Due)
	}
	return sum
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// Person returns a known person.
func (s *Snapshot) Person(id string) (PersonView, bool) {
	for _, p := range s.People {
		if p.ID == id {
			return p, true
		}
	}
	return PersonView{}, false
}

// Deal returns a deal.
func (s *Snapshot) Deal(id string) (DealView, bool) {
	for _, d := range s.Deals {
		if d.ID == id {
			return d, true
		}
	}
	return DealView{}, false
}

// Search finds people and deals whose names, call names, aliases, titles, departments or
// accounts contain the query.
func (s *Snapshot) Search(q string) ([]PersonView, []DealView) {
	q = strings.TrimSpace(q)
	var ps []PersonView
	var ds []DealView
	if q == "" {
		return s.People, s.Deals
	}
	for _, p := range s.People {
		hay := []string{p.Name, p.CallName, p.Title, p.Dept, p.Account}
		hay = append(hay, p.Aliases...)
		for _, h := range hay {
			if strings.Contains(h, q) || strings.Contains(q, h) && len([]rune(h)) >= 2 {
				ps = append(ps, p)
				break
			}
		}
	}
	for _, d := range s.Deals {
		if strings.Contains(d.Name, q) || strings.Contains(q, d.Account) {
			ds = append(ds, d)
		}
	}
	return ps, ds
}

// Mentions returns the known people a rep's phrase could mean: call name or alias equal.
func (s *Snapshot) Mentions(name string) []PersonView {
	var out []PersonView
	for _, p := range s.People {
		if p.CallName == name || p.Name == name || contains(p.Aliases, name) {
			out = append(out, p)
		}
	}
	return out
}
