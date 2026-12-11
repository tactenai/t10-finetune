package reviewapp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

var linkRE = regexp.MustCompile(`(?:href|action|src)="([^"]*)"|location\.href='([^']*)'`)

// TestEveryLinkStaysUnderBase mounts the app at /p/demo, crawls every page reachable from
// the queue, and fails on any link, form or redirect that leaves the base path.
func TestEveryLinkStaysUnderBase(t *testing.T) {
	f := setup(t, nil)
	const base = "/p/demo"
	f.srv.SetBase(base)
	mux := http.NewServeMux()
	mux.Handle(base+"/", http.StripPrefix(base, f.srv))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Data that makes every page and action appear.
	r1 := f.queued(t, "How long do refunds take?", "14 days.", 4)
	r2 := f.queued(t, "Do you ship abroad?", "Yes.", 2)
	agent := curation.Author{Name: "agent:stub", Kind: curation.Agent}
	b, _ := f.s.CreateBatch(ctx, alice, "be shorter", "stub", []string{r1.ID})
	f.s.CreateProposal(ctx, agent, curation.ProposalInput{RecordID: r1.ID, BaseRev: r1.RevisionID, BatchID: b.ID,
		Messages: []curation.Message{{Role: "user", Content: "How long do refunds take?"}, {Role: "assistant", Content: "14 days from receipt."}}, Explanation: "exact"})
	f.s.SuggestGuideline(ctx, agent, curation.GuidelineReview, "Give exact day counts.", "3 corrections")
	rd, _ := f.s.CreateRound(ctx, alice, curation.NewRound{Model: "teacher", TaskSet: "tasks.jsonl@abc", Attempts: 1})
	f.s.CreateRecord(ctx, importer, curation.NewRecord{Messages: []curation.Message{{Role: "user", Content: "look up r_1"},
		{Role: "assistant", ToolCalls: []curation.ToolCall{{ID: "c1", Name: "get_record", Arguments: []byte(`{"id":"r_1"}`)}}},
		{Role: "tool", ToolCallID: "c1", Content: `{"state":"draft"}`}, {Role: "assistant", Content: "A draft."}},
		Provenance: curation.Provenance{Origin: curation.OriginRound, Round: rd.ID, Attempt: 1}})

	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	check := func(from, link string) {
		t.Helper()
		if link == "" || strings.HasPrefix(link, "#") || strings.HasPrefix(link, "?") || strings.HasPrefix(link, "data:") {
			return
		}
		if !strings.HasPrefix(link, base+"/") {
			t.Errorf("%s links outside the base: %q", from, link)
		}
	}
	seen := map[string]bool{}
	queue := []string{base + "/"}
	pages := 0
	for len(queue) > 0 && pages < 200 {
		p := queue[0]
		queue = queue[1:]
		key := strings.SplitN(p, "?", 2)[0]
		if seen[key] {
			continue
		}
		seen[key] = true
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		pages++
		if loc := resp.Header.Get("Location"); loc != "" {
			check(p+" (redirect)", loc)
			queue = append(queue, loc)
			continue
		}
		if resp.StatusCode != 200 {
			t.Errorf("GET %s: %d", p, resp.StatusCode)
			continue
		}
		for _, m := range linkRE.FindAllStringSubmatch(string(body), -1) {
			link := m[1] + m[2]
			link = strings.ReplaceAll(link, "&amp;", "&")
			check(p, link)
			if strings.HasPrefix(link, base+"/") && !strings.Contains(link, "/static/") && strings.Contains(string(body), `href="`+m[1]+`"`) {
				queue = append(queue, link)
			}
		}
	}
	if pages < 8 {
		t.Fatalf("crawled only %d pages", pages)
	}
	// Form posts redirect inside the base too.
	for path, form := range map[string]url.Values{
		"/records/" + r2.ID + "/approve":     {},
		"/records/" + r1.ID + "/reject":      {"reason": {"wrong"}},
		"/guidelines":                        {"kind": {"review"}, "body": {"Be exact."}},
		"/rounds/" + rd.ID + "/approve-rest": {},
	} {
		resp, err := c.PostForm(ts.URL+base+path, form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		check("POST "+path, resp.Header.Get("Location"))
	}
}
