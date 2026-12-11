package curation

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestBundleMovesAProjectIntoATenant(t *testing.T) {
	src, err := OpenProject(filepath.Join(t.TempDir(), "c.db"), "sales")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	r := newRec(t, src)
	src.AddRevision(ctx, reviewer, r.ID, qa("What is 2+2?", "Four"), "words")
	src.SetState(ctx, tool, r.ID, StateNeedsReview, "checked")
	p, _ := src.CreateProposal(ctx, bot, ProposalInput{RecordID: r.ID, Messages: qa("What is 2+2?", "4 (four)")})
	src.PutSignal(ctx, Signal{RecordID: r.ID, Kind: SignalScore, Name: "judge", Value: 4})
	src.AddGuideline(ctx, reviewer, GuidelineReview, "be exact")
	src.SuggestGuideline(ctx, bot, GuidelineReview, "use digits", "")
	src.PutArtifact(ctx, ArtifactEntry{Kind: ArtifactDataset, Key: "v1", Summary: json.RawMessage(`{"x":1}`)})
	newRec(t, src)

	b, err := src.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b) // as it travels to the module
	var got Bundle
	json.Unmarshal(raw, &got)

	eachBackend(t, func(t *testing.T, o opener, root *Store) {
		dst := root.For(Scope{Tenant: "ten_a", Project: "sales"})
		dst.SetReviewers([]string{reviewer.Name})
		var in Bundle
		json.Unmarshal(raw, &in)
		counts, err := dst.Import(ctx, &in)
		if err != nil {
			t.Fatal(err)
		}
		if counts["records"] != 2 || counts["revisions"] != 3 || counts["proposals"] != 1 || counts["guidelines"] != 1 || counts["artifact_index"] != 1 {
			t.Fatalf("counts %v", counts)
		}
		rec, err := dst.Get(ctx, r.ID)
		if err != nil || rec.Messages[1].Content != "Four" || rec.State != StateNeedsReview {
			t.Fatalf("record %+v %v", rec, err)
		}
		revs, _ := dst.Revisions(ctx, r.ID)
		if len(revs) != 2 || revs[1].ParentID != revs[0].ID || revs[1].Author.Name != "alice" {
			t.Fatalf("revisions %+v", revs)
		}
		// The proposal still points at the record's current revision, so it can be accepted.
		ps, _ := dst.Proposals(ctx, ProposalFilter{})
		if len(ps) != 1 || ps[0].BaseRev != rec.RevisionID {
			t.Fatalf("proposal base %d, current %d (was %d)", ps[0].BaseRev, rec.RevisionID, p.BaseRev)
		}
		if _, err := dst.AcceptProposal(ctx, reviewer, ps[0].ID); err != nil {
			t.Fatal(err)
		}
		// A project with records refuses a second import.
		var again Bundle
		json.Unmarshal(raw, &again)
		if _, err := dst.Import(ctx, &again); !errors.Is(err, ErrNotEmpty) {
			t.Fatalf("second import: %v", err)
		}
	})
}
