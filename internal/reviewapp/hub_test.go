package reviewapp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/quality"
)

type hubFixture struct {
	stores map[string]*curation.Store
	srvs   map[string]*Server
	ts     *httptest.Server
	c      *http.Client
}

func newHubFixture(t *testing.T, reviewer string, reviewers map[string][]string) *hubFixture {
	t.Helper()
	f := &hubFixture{stores: map[string]*curation.Store{}}
	servers := map[string]*Server{}
	for name, list := range reviewers {
		s, err := curation.OpenProject(filepath.Join(t.TempDir(), "c.db"), name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		s.SetReviewers(list)
		qc := quality.Config{Coverage: map[string]int{"returns": 2}}
		qc.Defaults()
		srv, err := New(s, curation.Author{Name: reviewer, Kind: curation.Human}, qc, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.stores[name], servers[name] = s, srv
	}
	f.srvs = servers
	h, err := NewHub(curation.Author{Name: reviewer, Kind: curation.Human}, servers)
	if err != nil {
		t.Fatal(err)
	}
	f.ts = httptest.NewServer(h)
	t.Cleanup(f.ts.Close)
	f.c = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return f
}

func (f *hubFixture) queued(t *testing.T, project, q string) string {
	t.Helper()
	s := f.stores[project]
	r, err := s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: q}, {Role: "assistant", Content: "ok"}},
		Category: "returns", Provenance: curation.Provenance{Origin: curation.OriginImport}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(ctx, importer, r.ID, curation.StateNeedsReview, "checked")
	return r.ID
}

func (f *hubFixture) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	resp, err := f.c.Get(f.ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// TestTwoProjects: felix reviews both projects; the home page lists both with their queue
// counts, and choosing sales opens its queue.
func TestTwoProjects(t *testing.T) {
	f := newHubFixture(t, "felix", map[string][]string{"sales": {"felix"}, "order-management": {"felix", "bob"}})
	f.queued(t, "sales", "张主任下周二见面")
	f.queued(t, "sales", "王校说预算批了")
	f.queued(t, "order-management", "Where is my order?")
	resp, body := f.get(t, "/")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for _, want := range []string{`href="/p/sales/queue"`, `href="/p/order-management/queue"`, "Projects you review", "returns 0/2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("home lacks %q:\n%s", want, body)
		}
	}
	if !regexpRow(body, "sales", "2") || !regexpRow(body, "order-management", "1") {
		t.Fatalf("queue counts:\n%s", body)
	}
	resp, body = f.get(t, "/p/sales/queue")
	if resp.StatusCode != 200 || !strings.Contains(body, "张主任下周二见面") || strings.Contains(body, "Where is my order?") || !strings.Contains(body, "Project · sales") {
		t.Fatalf("%d\n%s", resp.StatusCode, body)
	}
	for _, m := range linkRE.FindAllStringSubmatch(body, -1) {
		if l := m[1] + m[2]; !strings.HasPrefix(l, "/p/sales/") && l != "/?all=1" && !strings.HasPrefix(l, "data:") {
			t.Fatalf("link outside the project: %q", l)
		}
	}
	if !strings.Contains(body, `<option value="/p/order-management/queue">`) || !strings.Contains(body, `<option value="/p/sales/queue" selected>`) {
		t.Fatalf("no switcher:\n%s", body)
	}
}

func regexpRow(body, project, pending string) bool {
	i := strings.Index(body, `<a href="/p/`+project+`/queue"><b>`+project+`</b></a></td><td>`+pending+`</td>`)
	return i >= 0
}

// TestSwitchingProjects: an approval in sales leaves order-management's queue and audit
// trail unchanged.
func TestSwitchingProjects(t *testing.T) {
	f := newHubFixture(t, "felix", map[string][]string{"sales": nil, "order-management": nil})
	sales := f.queued(t, "sales", "张主任下周二见面")
	om := f.queued(t, "order-management", "Where is my order?")
	resp, err := f.c.PostForm(f.ts.URL+"/p/sales/records/"+sales+"/approve", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/p/sales/") {
		t.Fatalf("redirect %q", loc)
	}
	if r, _ := f.stores["sales"].Get(ctx, sales); r.State != curation.StateApproved {
		t.Fatalf("sales record %s", r.State)
	}
	if r, _ := f.stores["order-management"].Get(ctx, om); r.State != curation.StateNeedsReview {
		t.Fatalf("support record %s", r.State)
	}
	if _, body := f.get(t, "/p/order-management/queue"); !strings.Contains(body, "Where is my order?") {
		t.Fatal("support queue changed")
	}
	changes, _ := f.stores["order-management"].StateChanges(ctx, om)
	for _, c := range changes {
		if c.Author.Name == "felix" {
			t.Fatalf("approval in the wrong audit trail: %+v", c)
		}
	}
	// A record id from one project is not found in the other.
	if resp, _ := f.get(t, "/p/order-management/records/"+sales); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-project record: %d", resp.StatusCode)
	}
}

// TestHomeOpensTheOnlyReviewedProject: bob reviews only order-management, so / opens it and
// sales is listed read-only.
func TestHomeOpensTheOnlyReviewedProject(t *testing.T) {
	f := newHubFixture(t, "bob", map[string][]string{"sales": {"felix"}, "order-management": {"bob"}})
	resp, _ := f.get(t, "/")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/p/order-management/queue" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, body := f.get(t, "/?all=1")
	if !strings.Contains(body, "Other projects") || !strings.Contains(body, "felix") {
		t.Fatalf("%s", body)
	}
}

// TestDatasetSummary: a sales dataset version lists sales records only, coverage against the
// sales targets, and the sales reviewers who approved them; another project's version copied
// into the directory is not shown.
func TestDatasetSummary(t *testing.T) {
	f := newHubFixture(t, "felix", map[string][]string{"sales": {"felix"}, "order-management": nil})
	s := f.stores["sales"]
	felix := curation.Author{Name: "felix", Kind: curation.Human}
	for _, q := range []string{"张主任下周二见面", "王校说预算批了", "李科长要报价"} {
		id := f.queued(t, "sales", q)
		if err := s.SetState(ctx, felix, id, curation.StateApproved, ""); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	v, err := datasets.Build(ctx, s, datasets.BuildOptions{OutDir: dir, Project: "sales", Ratios: datasets.Ratios{Train: 1}})
	if err != nil {
		t.Fatal(err)
	}
	om := f.stores["order-management"]
	id := f.queued(t, "order-management", "Where is my order?")
	om.SetState(ctx, felix, id, curation.StateApproved, "")
	if _, err := datasets.Build(ctx, om, datasets.BuildOptions{OutDir: dir, Project: "order-management", Ratios: datasets.Ratios{Train: 1}}); err != nil {
		t.Fatal(err)
	}
	// Point both apps at the shared directory: each must show only its own versions.
	srvs := f.srvs
	srvs["sales"].DatasetsDir, srvs["order-management"].DatasetsDir = dir, dir
	_, body := f.get(t, "/p/sales/datasets")
	if !strings.Contains(body, v.Manifest.Version) || strings.Count(body, `href="/p/sales/datasets/`) != 1 {
		t.Fatalf("datasets list:\n%s", body)
	}
	resp, body := f.get(t, "/p/sales/datasets/"+v.Manifest.Version)
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	for _, want := range []string{"Project sales", "felix · 3", "returns</td><td>3</td><td>2", "v0 · 3"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dataset page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, id) {
		t.Fatal("order-management record listed in a sales dataset")
	}
}
