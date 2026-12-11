package sales

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// GeneratorVersion changes whenever the generator's output for a seed changes.
const GeneratorVersion = 1

// CST is China Standard Time (no tzdata needed).
var CST = time.FixedZone("CST", 8*3600)

// Splits for worlds: train worlds feed training data, eval worlds only gold sets.
const (
	SplitTrain = "train"
	SplitEval  = "eval"
)

// World is a seeded synthetic sales world for one pack: accounts, deals, people with per-deal
// roles and aliases, and an append-only ledger over a period.
type World struct {
	ID               string         `json:"id"` // <split>-<pack>-<seed>
	Synthetic        bool           `json:"synthetic"`
	Split            string         `json:"split"`
	Pack             string         `json:"pack"`
	PackVersion      int            `json:"pack_version"`
	Seed             int64          `json:"seed"`
	GeneratorVersion int            `json:"generator_version"`
	Start            time.Time      `json:"start"`
	Days             int            `json:"days"`
	Accounts         []Account      `json:"accounts"`
	Deals            []Deal         `json:"deals"`
	People           []Person       `json:"people"`
	Ledger           []LedgerRecord `json:"ledger"`
	Collisions       []Collision    `json:"collisions"`
}

// Account is a customer organisation.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	City string `json:"city"`
	Kind string `json:"kind"`
}

// Deal is an opportunity at an account.
type Deal struct {
	ID        string            `json:"id"`
	AccountID string            `json:"account_id"`
	Name      string            `json:"name"`
	Product   string            `json:"product"`
	AmountWan int               `json:"amount_wan"`
	Roles     map[string]string `json:"roles"` // stakeholder id → role id
}

// Person is a stakeholder at an account.
type Person struct {
	ID        string `json:"id"`
	AccountID string `json:"account_id"`
	Surname   string `json:"surname"`
	Given     string `json:"given"`
	Title     string `json:"title"`
	Dept      string `json:"dept"`
}

// FullName is surname + given name.
func (p Person) FullName() string { return p.Surname + p.Given }

// CallName is how reps usually say it: surname + title (张主任).
func (p Person) CallName() string { return p.Surname + p.Title }

// LedgerRecord is one immutable action record. Corrections are new records that reference
// the original (Corrects); nothing is ever edited.
type LedgerRecord struct {
	ID            string    `json:"id"`
	OccurredAt    time.Time `json:"occurred_at"`
	RecordedAt    time.Time `json:"recorded_at"`
	DealID        string    `json:"deal_id,omitempty"`
	StakeholderID string    `json:"stakeholder_id,omitempty"`
	ActionType    string    `json:"action_type,omitempty"`
	Intent        string    `json:"intent"`
	Facts         []Fact    `json:"facts,omitempty"`
	Note          string    `json:"note"`
	Corrects      string    `json:"corrects,omitempty"`
}

// Fact is one thing a record established.
type Fact struct {
	Kind          string `json:"kind"` // person_added, role, alias, dimension, person_field, stage, next_step, task_done, task_rescheduled, task_dropped
	StakeholderID string `json:"stakeholder_id,omitempty"`
	DealID        string `json:"deal_id,omitempty"`
	Key           string `json:"key,omitempty"`
	Value         string `json:"value,omitempty"`
	Due           string `json:"due,omitempty"`  // YYYY-MM-DD
	Task          string `json:"task,omitempty"` // next-step id
}

// Collision is a name reps can't resolve without asking.
type Collision struct {
	Kind   string   `json:"kind"` // same_call_name, similar_account
	Name   string   `json:"name"`
	IDs    []string `json:"ids"`
	Detail string   `json:"detail"`
}

// WorldOptions tune a world. Zero values take the defaults.
type WorldOptions struct {
	Seed     int64
	Split    string
	Start    time.Time // default 2026-10-12 (a Monday), 00:00 CST
	Days     int       // default 56
	Accounts int       // default 8
	// Ambiguity: how many surname-and-title collisions and similar account pairs to make
	// (at least 1 each by default), and the share of accounts with several deals.
	CallNameCollisions int     // default 2
	SimilarAccounts    int     // default 1
	MultiDealRate      float64 // default 0.4
	MultiRoleRate      float64 // default 0.5: of multi-deal accounts, share where a person has roles on both
}

func (o *WorldOptions) defaults() {
	if o.Split == "" {
		o.Split = SplitTrain
	}
	if o.Start.IsZero() {
		o.Start = time.Date(2026, 10, 12, 0, 0, 0, 0, CST)
	}
	if o.Days == 0 {
		o.Days = 56
	}
	if o.Accounts == 0 {
		o.Accounts = 8
	}
	if o.CallNameCollisions == 0 {
		o.CallNameCollisions = 2
	}
	if o.SimilarAccounts == 0 {
		o.SimilarAccounts = 1
	}
	if o.MultiDealRate == 0 {
		o.MultiDealRate = 0.4
	}
	if o.MultiRoleRate == 0 {
		o.MultiRoleRate = 0.5
	}
}

// WorldID is the id of a world: <split>-<pack>-<seed>.
func WorldID(split, pack string, seed int64) string {
	return fmt.Sprintf("%s-%s-%d", split, pack, seed)
}

// SplitOfWorld returns the split encoded in a world id ("" if it isn't one).
func SplitOfWorld(id string) string {
	split, _, _ := strings.Cut(id, "-")
	if split == SplitTrain || split == SplitEval {
		return split
	}
	return ""
}

// GenerateWorld builds a world deterministically from the pack and options. No model call.
func GenerateWorld(p *Pack, o WorldOptions) (*World, error) {
	o.defaults()
	if o.Split != SplitTrain && o.Split != SplitEval {
		return nil, fmt.Errorf("split must be %s or %s", SplitTrain, SplitEval)
	}
	if o.Accounts < 3 {
		return nil, fmt.Errorf("a world needs at least 3 accounts")
	}
	// Pack id and split are mixed into the seed so train and eval worlds never coincide.
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%d", p.ID, o.Split, o.Seed, GeneratorVersion)))
	var s int64
	for _, b := range h[:8] {
		s = s<<8 | int64(b)
	}
	g := &gen{r: rand.New(rand.NewSource(s)), p: p, o: o}
	w := &World{ID: WorldID(o.Split, p.ID, o.Seed), Synthetic: true, Split: o.Split, Pack: p.ID, PackVersion: p.Version,
		Seed: o.Seed, GeneratorVersion: GeneratorVersion, Start: o.Start, Days: o.Days}
	g.w = w
	g.accounts()
	g.people()
	g.deals()
	g.collisions()
	g.history()
	return w, nil
}

type gen struct {
	r     *rand.Rand
	p     *Pack
	o     WorldOptions
	w     *World
	inst  map[string]institution // account id → template
	n     int
	later map[string]int // person id → day introduced (0 = initial roster)
}

func (g *gen) pick(xs []string) string { return xs[g.r.Intn(len(xs))] }

func (g *gen) id(prefix string) string {
	g.n++
	return fmt.Sprintf("%s%03d", prefix, g.n)
}

func (g *gen) accounts() {
	g.inst = map[string]institution{}
	used := map[string]bool{}
	cities := append([]string{}, henanCities...)
	g.r.Shuffle(len(cities), func(i, j int) { cities[i], cities[j] = cities[j], cities[i] })
	ci := 0
	add := func(name, city string, in institution) {
		a := Account{ID: g.id("acc_"), Name: name, City: city, Kind: in.Kind}
		used[name] = true
		g.w.Accounts = append(g.w.Accounts, a)
		g.inst[a.ID] = in
	}
	// Similar account pairs first, so ambiguity is guaranteed.
	for i := 0; i < g.o.SimilarAccounts && i < len(similarPairs); i++ {
		pair := similarPairs[g.r.Intn(len(similarPairs))]
		city := cities[ci%len(cities)]
		ci++
		a, b := strings.ReplaceAll(pair[0], "{city}", city), strings.ReplaceAll(pair[1], "{city}", city)
		if used[a] || used[b] {
			continue
		}
		in := institutions[0]
		if strings.Contains(a, "大学") {
			in = institutions[6]
		} else if strings.Contains(a, "医院") {
			in = institutions[4]
		}
		add(a, city, in)
		add(b, city, in)
		g.w.Collisions = append(g.w.Collisions, Collision{Kind: "similar_account", Name: a + " / " + b,
			IDs: []string{g.w.Accounts[len(g.w.Accounts)-2].ID, g.w.Accounts[len(g.w.Accounts)-1].ID}, Detail: "account names reps confuse"})
	}
	for len(g.w.Accounts) < g.o.Accounts {
		in := institutions[g.r.Intn(len(institutions))]
		city := cities[ci%len(cities)]
		ci++
		name := strings.ReplaceAll(in.Pattern, "{city}", city)
		if used[name] {
			continue
		}
		add(name, city, in)
	}
}

func (g *gen) newPerson(acc string, title string) Person {
	in := g.inst[acc]
	if title == "" {
		title = g.pick(in.Titles)
	}
	return Person{ID: g.id("p_"), AccountID: acc, Surname: g.pick(surnames), Given: g.pick(givenNames), Title: title, Dept: g.pick(in.Depts)}
}

func (g *gen) people() {
	g.later = map[string]int{}
	for _, a := range g.w.Accounts {
		n := 3 + g.r.Intn(3)
		titles := map[string]bool{}
		for i := 0; i < n; i++ {
			p := g.newPerson(a.ID, "")
			// Unique call names inside one account: reps would use the full name otherwise.
			for tries := 0; titles[p.CallName()] && tries < 20; tries++ {
				p = g.newPerson(a.ID, "")
			}
			titles[p.CallName()] = true
			g.w.People = append(g.w.People, p)
			if i == n-1 && g.r.Float64() < 0.5 {
				g.later[p.ID] = 7 + g.r.Intn(g.o.Days-14) // joins the decision chain later
			}
		}
	}
}

func (g *gen) accountPeople(acc string) []*Person {
	var out []*Person
	for i := range g.w.People {
		if g.w.People[i].AccountID == acc {
			out = append(out, &g.w.People[i])
		}
	}
	return out
}

func (g *gen) deals() {
	products := g.p.Products
	if len(products) == 0 {
		products = []string{"数据平台"}
	}
	for _, a := range g.w.Accounts {
		n := 1
		if g.r.Float64() < g.o.MultiDealRate {
			n = 2
		}
		people := g.accountPeople(a.ID)
		var shared *Person
		if n == 2 && g.r.Float64() < g.o.MultiRoleRate {
			shared = people[g.r.Intn(len(people))]
		}
		prods := append([]string{}, products...)
		g.r.Shuffle(len(prods), func(i, j int) { prods[i], prods[j] = prods[j], prods[i] })
		for i := 0; i < n; i++ {
			amount := (20 + g.r.Intn(60)) * 10
			d := Deal{ID: g.id("deal_"), AccountID: a.ID, Product: prods[i%len(prods)], AmountWan: amount, Roles: map[string]string{}}
			d.Name = fmt.Sprintf("%s · %s · %d万", a.Name, d.Product, amount)
			roles := make([]string, len(g.p.Roles))
			for j, r := range g.p.Roles {
				roles[j] = r.ID
			}
			order := g.r.Perm(len(people))
			k := 2 + g.r.Intn(len(people)-1)
			for j := 0; j < k && j < len(order); j++ {
				d.Roles[people[order[j]].ID] = roles[j%len(roles)]
			}
			if shared != nil {
				// Same person, a different role on each deal.
				d.Roles[shared.ID] = roles[(i+1)%len(roles)]
			}
			g.w.Deals = append(g.w.Deals, d)
		}
	}
}

// collisions gives people at different accounts the same surname and title.
func (g *gen) collisions() {
	tries := 0
	for made := 0; made < g.o.CallNameCollisions && tries < 200; tries++ {
		a := &g.w.People[g.r.Intn(len(g.w.People))]
		b := &g.w.People[g.r.Intn(len(g.w.People))]
		if a.AccountID == b.AccountID || g.later[a.ID] > 0 || g.later[b.ID] > 0 {
			continue
		}
		// b becomes a's namesake if b's account has that title and no one else there has it.
		if !contains(g.inst[b.AccountID].Titles, a.Title) {
			continue
		}
		clash := false
		for _, q := range g.accountPeople(b.AccountID) {
			if q.ID != b.ID && q.CallName() == a.Surname+a.Title {
				clash = true
			}
		}
		if clash || a.CallName() == b.CallName() {
			continue
		}
		b.Surname, b.Title = a.Surname, a.Title
		for b.Given == a.Given {
			b.Given = g.pick(givenNames)
		}
		made++
	}
	byName := map[string][]string{}
	for _, p := range g.w.People {
		byName[p.CallName()] = append(byName[p.CallName()], p.ID)
	}
	for _, n := range sortedKeys(byName) {
		ids := byName[n]
		accs := map[string]bool{}
		for _, id := range ids {
			accs[g.person(id).AccountID] = true
		}
		if len(ids) > 1 && len(accs) > 1 {
			var where []string
			for _, id := range ids {
				p := g.person(id)
				where = append(where, p.FullName()+"（"+g.account(p.AccountID).Name+"）")
			}
			g.w.Collisions = append(g.w.Collisions, Collision{Kind: "same_call_name", Name: n, IDs: ids, Detail: strings.Join(where, "、")})
		}
	}
}

func (g *gen) person(id string) *Person {
	for i := range g.w.People {
		if g.w.People[i].ID == id {
			return &g.w.People[i]
		}
	}
	return nil
}

func (g *gen) account(id string) Account {
	for _, a := range g.w.Accounts {
		if a.ID == id {
			return a
		}
	}
	return Account{}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Aliases are the learned short names for a person (老王, 王校).
func Aliases(p Person) []string {
	out := []string{"老" + p.Surname}
	if s, ok := shortTitle[p.Title]; ok {
		out = append(out, p.Surname+s)
	}
	return out
}

// history simulates the ledger day by day.
func (g *gen) history() {
	w := g.w
	at := func(day, hour, min int) time.Time {
		return w.Start.AddDate(0, 0, day).Add(time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute)
	}
	recID := 0
	add := func(r LedgerRecord) {
		recID++
		r.ID = fmt.Sprintf("rec_%04d", recID)
		w.Ledger = append(w.Ledger, r)
	}
	// Day 0: the initial roster, roles and aliases, recorded by the import.
	var facts []Fact
	for _, p := range w.People {
		if g.later[p.ID] > 0 {
			continue
		}
		facts = append(facts, Fact{Kind: "person_added", StakeholderID: p.ID})
		if g.r.Float64() < 0.4 {
			facts = append(facts, Fact{Kind: "alias", StakeholderID: p.ID, Value: Aliases(p)[g.r.Intn(len(Aliases(p)))]})
		}
	}
	for _, d := range w.Deals {
		for _, pid := range sortedKeys(d.Roles) {
			if g.later[pid] == 0 {
				facts = append(facts, Fact{Kind: "role", StakeholderID: pid, DealID: d.ID, Value: d.Roles[pid]})
			}
		}
		facts = append(facts, Fact{Kind: "stage", DealID: d.ID, Value: g.p.Stages[g.r.Intn(min(3, len(g.p.Stages)))].ID})
	}
	add(LedgerRecord{OccurredAt: w.Start, RecordedAt: w.Start.Add(8 * time.Hour), Intent: "Import", Facts: facts, Note: "初始导入：客户、商机、关键人"})

	dimState := map[string]string{} // deal|dim → state
	stage := map[string]int{}       // deal → stage index
	type task struct {
		id, deal, due string
	}
	var open []task
	for day := 1; day < w.Days; day++ {
		wd := w.Start.AddDate(0, 0, day).Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			continue
		}
		// People who join the decision chain today.
		for _, pid := range sortedKeys(g.later) {
			if g.later[pid] != day {
				continue
			}
			p := g.person(pid)
			var fs []Fact
			fs = append(fs, Fact{Kind: "person_added", StakeholderID: pid})
			var deal string
			for _, d := range w.Deals {
				if r, ok := d.Roles[pid]; ok {
					fs = append(fs, Fact{Kind: "role", StakeholderID: pid, DealID: d.ID, Value: r})
					deal = d.ID
				}
			}
			add(LedgerRecord{OccurredAt: at(day, 9, 30), RecordedAt: at(day, 11, 0), DealID: deal, StakeholderID: pid, Intent: "UpsertStakeholder",
				Facts: fs, Note: fmt.Sprintf("新增关键人：%s%s %s", p.Dept, p.CallName(), p.FullName())})
		}
		for _, d := range w.Deals {
			if g.r.Float64() > 0.3 {
				continue
			}
			var known []string
			for _, pid := range sortedKeys(d.Roles) {
				if g.later[pid] == 0 || g.later[pid] < day {
					known = append(known, pid)
				}
			}
			if len(known) == 0 {
				continue
			}
			pid := known[g.r.Intn(len(known))]
			p := g.person(pid)
			hour := 9 + g.r.Intn(8)
			occ := at(day, hour, 0)
			rec := occ.Add(time.Duration(1+g.r.Intn(4)) * time.Hour)
			if g.r.Float64() < 0.2 {
				rec = at(day+1, 8, 30) // next-morning close-out
			}
			action := g.pick(g.p.ActionTypes)
			r := LedgerRecord{OccurredAt: occ, RecordedAt: rec, DealID: d.ID, StakeholderID: pid, ActionType: action, Intent: "LogAction",
				Note: fmt.Sprintf("%s：%s %s", action, g.account(d.AccountID).Name, p.CallName())}
			if g.r.Float64() < 0.6 {
				dim := g.p.Dimensions[g.r.Intn(len(g.p.Dimensions))]
				k := d.ID + "|" + dim.ID
				next := map[string]string{"": "half", "half": "full", "full": "full"}[dimState[k]]
				dimState[k] = next
				r.Facts = append(r.Facts, Fact{Kind: "dimension", DealID: d.ID, Key: dim.ID, Value: next})
				r.Note += fmt.Sprintf("；%s %s", dim.Label, map[string]string{"half": "知道一半", "full": "清楚了"}[next])
			}
			if g.r.Float64() < 0.2 {
				f := g.p.PersonFields[g.r.Intn(len(g.p.PersonFields))]
				v := g.pick(personFacts[fieldKind(f)])
				r.Facts = append(r.Facts, Fact{Kind: "person_field", StakeholderID: pid, Key: f.ID, Value: v})
				r.Note += "；" + v
			}
			if g.r.Float64() < 0.08 && stage[d.ID] < 2 {
				stage[d.ID]++
				r.Facts = append(r.Facts, Fact{Kind: "stage", DealID: d.ID, Value: g.p.Stages[stage[d.ID]].ID})
			}
			// Settle an open next step for this deal: done, rescheduled or dropped.
			for i, t := range open {
				if t.deal != d.ID {
					continue
				}
				switch x := g.r.Float64(); {
				case x < 0.5:
					r.Facts = append(r.Facts, Fact{Kind: "task_done", DealID: d.ID, Task: t.id})
					open = append(open[:i], open[i+1:]...)
				case x < 0.75:
					due := at(day+3+g.r.Intn(7), 0, 0).Format("2006-01-02")
					r.Facts = append(r.Facts, Fact{Kind: "task_rescheduled", DealID: d.ID, Task: t.id, Due: due})
					open[i].due = due
					r.Note += "；改期到" + due
				}
				break
			}
			if g.r.Float64() < 0.6 {
				due := at(day+2+g.r.Intn(8), 0, 0).Format("2006-01-02")
				what := g.pick(g.p.ActionTypes) + "：" + p.CallName()
				r.Facts = append(r.Facts, Fact{Kind: "next_step", DealID: d.ID, StakeholderID: pid, Value: what, Due: due})
				r.Note += "；下一步 " + what + " " + due
			}
			add(r)
			idx := len(w.Ledger) - 1
			for _, f := range w.Ledger[idx].Facts {
				if f.Kind == "next_step" {
					open = append(open, task{id: w.Ledger[idx].ID, deal: d.ID, due: f.Due})
				}
			}
			// Sometimes the record named the wrong person; the rep corrects it later with a
			// compensating record that references it.
			if g.r.Float64() < 0.08 && len(known) > 1 {
				other := known[(indexOf(known, pid)+1)%len(known)]
				o := g.person(other)
				add(LedgerRecord{OccurredAt: rec.Add(2 * time.Hour), RecordedAt: rec.Add(2 * time.Hour), DealID: d.ID, StakeholderID: other, Intent: "Correct",
					Corrects: w.Ledger[idx].ID, Facts: []Fact{{Kind: "alias", StakeholderID: other, Value: Aliases(*o)[0]}},
					Note: fmt.Sprintf("更正：不是%s，是%s", p.CallName(), o.CallName())})
			}
		}
	}
	sort.SliceStable(w.Ledger, func(i, j int) bool { return w.Ledger[i].RecordedAt.Before(w.Ledger[j].RecordedAt) })
}

func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return -1
}

// Hash is the world's content hash.
func (w *World) Hash() string {
	b, _ := json.Marshal(w)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:16]
}

// Encode is the world file content (stable, indented JSON).
func (w *World) Encode() []byte {
	b, _ := json.MarshalIndent(w, "", "  ")
	return append(b, '\n')
}

// DecodeWorld parses a world file.
func DecodeWorld(b []byte) (*World, error) {
	var w World
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	if !w.Synthetic {
		return nil, fmt.Errorf("world %s is not marked synthetic", w.ID)
	}
	return &w, nil
}

// Summary describes a world for `ft sales world`.
func (w *World) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "world %s (hash %s): %d accounts, %d deals, %d people, %d ledger records over %d days from %s\n",
		w.ID, w.Hash(), len(w.Accounts), len(w.Deals), len(w.People), len(w.Ledger), w.Days, w.Start.Format("2006-01-02"))
	corr := 0
	for _, r := range w.Ledger {
		if r.Corrects != "" {
			corr++
		}
	}
	multi := map[string]int{}
	for _, d := range w.Deals {
		multi[d.AccountID]++
	}
	md := 0
	for _, n := range multi {
		if n > 1 {
			md++
		}
	}
	fmt.Fprintf(&b, "  accounts with several deals: %d; corrections in the history: %d\n", md, corr)
	fmt.Fprintf(&b, "  collisions: %d\n", len(w.Collisions))
	for _, c := range w.Collisions {
		fmt.Fprintf(&b, "    %s %s: %s\n", c.Kind, c.Name, c.Detail)
	}
	return b.String()
}

// Person returns a person by id.
func (w *World) Person(id string) (Person, bool) {
	for _, p := range w.People {
		if p.ID == id {
			return p, true
		}
	}
	return Person{}, false
}

// AccountName returns an account's name.
func (w *World) AccountName(id string) string {
	for _, a := range w.Accounts {
		if a.ID == id {
			return a.Name
		}
	}
	return id
}
