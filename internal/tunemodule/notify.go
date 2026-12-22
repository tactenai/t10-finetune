package tunemodule

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/reviewapp"
)

// notifyWindow is how far back finished jobs are told.
const notifyWindow = 7 * 24 * time.Hour

// notifier answers Workbench's bell, so a team hears of the work that waits for it:
//   - to reviewers: records waiting for review, and proposed-edit batches;
//   - to whoever started a job: an estimate waiting for them, and the job finishing, failing
//     or being interrupted;
//   - to the project's reviewers and operators: a run that failed or was cancelled at its
//     provider, and each run's verdict.
type notifier struct{ s *Server }

func (n notifier) Notifications(ctx context.Context, c module.Caller, _ string, limit int) ([]module.Notification, string, error) {
	s := n.s
	reads, err := s.Root.For(curation.Scope{Tenant: c.TenantID}).NotificationReads(ctx, c.UserID)
	if err != nil {
		return nil, "", err
	}
	type item struct {
		module.Notification
		at time.Time
	}
	var items []item
	add := func(id, to, title, kind string, at time.Time) {
		nt := module.Notification{ID: id, To: to, Title: title}
		nt.Event.Kind = kind
		if r, ok := reads[id]; ok {
			nt.ReadAt = &r
		}
		items = append(items, item{nt, at})
	}
	err = s.eachProject(ctx, c, func(q *Req) error {
		p := url.PathEscape(q.Project.Name)
		if q.Roles.Review {
			ps, err := q.Store.Proposals(ctx, curation.ProposalFilter{Status: curation.ProposalPending})
			if err != nil {
				return err
			}
			batches := map[string]int{}
			newest := map[string]time.Time{}
			for _, x := range ps {
				if x.BatchID == "" {
					continue
				}
				batches[x.BatchID]++
				if x.CreatedAt.After(newest[x.BatchID]) {
					newest[x.BatchID] = x.CreatedAt
				}
			}
			if n, newest, err := q.Store.WaitingForReview(ctx); err != nil {
				return err
			} else if n > 0 {
				// A new id when the waiting records change, so new work is told again.
				title := fmt.Sprintf("%d records wait for review in %s", n, q.Project.Name)
				if mine, ok := yourShare(ctx, q, c.UserID); ok {
					title = fmt.Sprintf("%d records wait for review in %s, %d in your share", n, q.Project.Name, mine)
				}
				add(fmt.Sprintf("review:%s:%d:%d", q.Project.Name, n, newest.UnixNano()), "p/"+p+"/review/queue", title, "review.waiting", newest)
			}
			for b, k := range batches {
				add("batch:"+q.Project.Name+":"+b, "p/"+p+"/review/batches/"+url.PathEscape(b),
					fmt.Sprintf("%d proposed edits wait in %s", k, q.Project.Name), "batch.waiting", newest[b])
			}
		}
		waiting, err := q.Store.AwaitingJobs(ctx, c.UserID, 20)
		if err != nil {
			return err
		}
		for _, j := range waiting {
			if !q.Roles.Operate {
				break // no longer an operator, so they can't confirm it
			}
			var est curation.JobEstimate
			json.Unmarshal(j.Estimate, &est)
			title := fmt.Sprintf("%s in %s waits for you to confirm $%.2f", enTitle(j.Kind), q.Project.Name, est.USD)
			if time.Since(est.At) > EstimateLife {
				title = fmt.Sprintf("%s in %s: its estimate expired; start it again", enTitle(j.Kind), q.Project.Name)
			}
			add("confirm:"+q.Project.Name+":"+j.ID, "p/"+p+"/jobs/"+url.PathEscape(j.ID), title, "job."+string(j.State), est.At)
		}
		js, err := q.Store.FinishedJobsSince(ctx, c.UserID, time.Now().Add(-notifyWindow), 20)
		if err != nil {
			return err
		}
		for _, j := range js {
			if j.Kind == "evaluation.run" && j.State == curation.JobSucceeded {
				continue // its verdict is told below, to the whole team
			}
			to := resultLink(q.Project.Name, j)
			if to == "" {
				to = "p/" + p + "/jobs/" + url.PathEscape(j.ID)
			}
			add("job:"+q.Project.Name+":"+j.ID, to,
				fmt.Sprintf("%s %s in %s", enTitle(j.Kind), j.State, q.Project.Name), "job."+string(j.State), j.FinishedAt)
		}
		if q.Roles.Review || q.Roles.Operate {
			if err := n.teamNews(ctx, q, add); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.After(items[j].at) })
	out := []module.Notification{}
	for i, it := range items {
		if limit > 0 && i >= limit {
			break
		}
		out = append(out, it.Notification)
	}
	return out, "", nil
}

func (n notifier) MarkRead(ctx context.Context, c module.Caller, ids []string) error {
	return n.s.Root.For(curation.Scope{Tenant: c.TenantID}).MarkNotificationsRead(ctx, c.UserID, ids)
}

// teamNews tells a project's reviewers and operators of runs that failed or were cancelled at
// their provider, and of verdicts, from the last notifyWindow.
func (n notifier) teamNews(ctx context.Context, q *Req, add func(id, to, title, kind string, at time.Time)) error {
	p := url.PathEscape(q.Project.Name)
	since := time.Now().Add(-notifyWindow)
	rs, err := q.Store.Artifacts(ctx, curation.ArtifactRun)
	if err != nil {
		return err
	}
	for _, e := range rs {
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		status := strOf(sm["status"])
		if status != string(providers.StatusFailed) && status != string(providers.StatusCancelled) {
			continue
		}
		at := e.CreatedAt
		if t, err := time.Parse(time.RFC3339, strOf(sm["finished_at"])); err == nil {
			at = t
		}
		if at.Before(since) {
			continue
		}
		add("run:"+q.Project.Name+":"+e.Key+":"+status, "p/"+p+"/runs/"+url.PathEscape(e.Key),
			fmt.Sprintf("Run %s %s in %s", e.Key, status, q.Project.Name), "run."+status, at)
	}
	es, err := q.Store.Artifacts(ctx, curation.ArtifactEvaluation)
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.CreatedAt.Before(since) {
			continue
		}
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		verdict := strOf(sm["verdict"])
		title := fmt.Sprintf("Run %s was evaluated in %s", e.Key, q.Project.Name)
		switch verdict {
		case "promote":
			title = fmt.Sprintf("Run %s passed the gate in %s", e.Key, q.Project.Name)
		case "reject":
			title = fmt.Sprintf("Run %s was rejected in %s: see what to improve", e.Key, q.Project.Name)
		}
		kind := "evaluation.done"
		if verdict != "" {
			kind = "evaluation." + verdict
		}
		add("verdict:"+q.Project.Name+":"+e.Key, "p/"+p+"/evaluations/"+url.PathEscape(e.Key), title, kind, e.CreatedAt)
	}
	return nil
}

// enTitle is a job kind's English title: the bell's notifications have one language.
func enTitle(kind string) string { return jobTitle(module.View{Lang: "en"}, kind) }

// yourShare is how many waiting records are shared out to reviewer, when the project shares
// them out (more than one reviewer, reviewer among them).
func yourShare(ctx context.Context, q *Req, reviewer string) (int, bool) {
	rs := q.Project.Settings.Reviewers
	if len(rs) < 2 || !slices.Contains(rs, reviewer) {
		return 0, false
	}
	ids, err := q.Store.IDsIn(ctx, curation.StateNeedsReview)
	if err != nil {
		return 0, false
	}
	n := 0
	for _, id := range ids {
		if reviewapp.Assignee(id, rs) == reviewer {
			n++
		}
	}
	return n, true
}
