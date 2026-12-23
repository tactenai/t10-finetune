package reviewapp

import (
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"t10-finetune/internal/harness"
	"t10-finetune/internal/ops"
	"t10-finetune/internal/sales"
)

// hasSales says the project has sales packs (extraction.packs in its quality settings).
func (s *Server) hasSales() bool { return s.Dir != "" && s.Quality.Extraction.Packs != "" }

type worldRow struct {
	ID, Pack, Split string
	Seed            int64
	Start           string
	Days            int
	Accounts        int
	People          int
	Deals           int
	Ledger          int
	Collisions      int
	Problem         string
}

type salesOverview struct {
	Intents []sales.Intent
	Packs   []ops.PackResult
	PackErr string
	Worlds  []worldRow
}

func (s *Server) salesPage(w http.ResponseWriter, r *http.Request) {
	if !s.hasSales() {
		http.NotFound(w, r)
		return
	}
	d := salesOverview{Intents: sales.Intents}
	paths, _ := filepath.Glob(filepath.Join(s.Quality.Extraction.Packs, "*.yaml"))
	sort.Strings(paths)
	res, err := ops.PackCheck(r.Context(), &ops.Env{Store: s.Store, Out: io.Discard}, paths)
	for i := range res {
		res[i].Path = filepath.Base(res[i].Path)
	}
	d.Packs = res
	if err != nil {
		d.PackErr = err.Error()
	}
	files, _ := filepath.Glob(filepath.Join(s.Quality.Extraction.Worlds, "*.json"))
	sort.Strings(files)
	env := harness.NewSalesEnv(s.Quality)
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		wo, err := env.World(id)
		if err != nil {
			d.Worlds = append(d.Worlds, worldRow{ID: id, Problem: err.Error()})
			continue
		}
		d.Worlds = append(d.Worlds, worldRow{ID: wo.ID, Pack: wo.Pack, Split: wo.Split, Seed: wo.Seed, Start: wo.Start.Format("2006-01-02"), Days: wo.Days,
			Accounts: len(wo.Accounts), People: len(wo.People), Deals: len(wo.Deals), Ledger: len(wo.Ledger), Collisions: len(wo.Collisions)})
	}
	s.render(w, r, "sales.html", page{Title: "Sales", Data: d})
}

// worldView is a world as of a time: the snapshot the sales sandbox serves then.
type worldView struct {
	W          *sales.World
	Snap       *sales.Snapshot
	AsOf       string // as the form shows it
	End        string
	Names      map[string]string // stakeholder id → call name, for roles and records
	Corrects   map[string]string // record id → the id of the record it corrects
	Problem    string
	Collisions []sales.Collision
}

const asOfLayout = "2006-01-02T15:04"

// parseAsOf reads an as_of time (a day, or a day and a time) in the worlds' time zone.
func parseAsOf(v string) (time.Time, bool) {
	for _, layout := range []string{asOfLayout, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, sales.CST); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (s *Server) worldPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.hasSales() || !validName(id) {
		http.NotFound(w, r)
		return
	}
	wo, err := harness.NewSalesEnv(s.Quality).World(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	end := wo.Start.In(sales.CST).AddDate(0, 0, wo.Days)
	asOf := end
	v := worldView{W: wo, End: end.Format(asOfLayout), Collisions: wo.Collisions}
	if q := r.URL.Query().Get("as_of"); q != "" {
		t, ok := parseAsOf(q)
		if !ok {
			v.Problem = "as_of is a day (2026-11-01) or a day and a time (2026-11-01T09:30); showing the end of the history"
		} else {
			asOf = t
		}
	}
	v.AsOf = asOf.In(sales.CST).Format(asOfLayout)
	v.Snap = sales.TakeSnapshot(wo, asOf) // the same snapshot the sandbox serves
	v.Names = map[string]string{}
	for _, p := range v.Snap.People {
		v.Names[p.ID] = p.CallName
	}
	s.render(w, r, "world.html", page{Title: "World " + wo.ID, Data: v})
}
