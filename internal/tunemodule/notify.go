package tunemodule

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// notifyWindow is how far back finished jobs are told.
const notifyWindow = 7 * 24 * time.Hour

// notifier answers Workbench's bell: proposed-edit batches waiting in projects the person
// reviews, and jobs they started that wait for them to confirm an estimate, finished, failed
// or were interrupted.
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
			title := fmt.Sprintf("%s in %s waits for you to confirm $%.2f", j.Kind, q.Project.Name, est.USD)
			if time.Since(est.At) > EstimateLife {
				title = fmt.Sprintf("%s in %s: its estimate expired; start it again", j.Kind, q.Project.Name)
			}
			add("confirm:"+q.Project.Name+":"+j.ID, "p/"+p+"/jobs/"+url.PathEscape(j.ID), title, "job."+string(j.State), est.At)
		}
		js, err := q.Store.FinishedJobsSince(ctx, c.UserID, time.Now().Add(-notifyWindow), 20)
		if err != nil {
			return err
		}
		for _, j := range js {
			to := resultLink(q.Project.Name, j)
			if to == "" {
				to = "p/" + p + "/jobs/" + url.PathEscape(j.ID)
			}
			add("job:"+q.Project.Name+":"+j.ID, to,
				fmt.Sprintf("%s %s in %s", j.Kind, j.State, q.Project.Name), "job."+string(j.State), j.FinishedAt)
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
