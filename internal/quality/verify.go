package quality

import (
	"context"
	"fmt"

	"t10-finetune/internal/curation"
)

// SessionVerifier verifies a session against the task it names (provenance.task_id),
// returning "pass", "fail" or "unverified" and a reason. The harness package installs it:
// verification runs sessions in sandboxes, which this package cannot depend on.
type SessionVerifier func(ctx context.Context, cfg Config, r *curation.Record) (verdict, reason string, err error)

var sessionVerifier SessionVerifier

// SetSessionVerifier installs the session verifier (done by the harness package's init).
func SetSessionVerifier(v SessionVerifier) { sessionVerifier = v }

// verifyRecord stores a session's verdict; records without a task id are skipped.
func verifyRecord(ctx context.Context, s *curation.Store, cfg Config, r *curation.Record) (string, error) {
	if r.Provenance.TaskID == "" || (r.ToolSet == "" && !curation.IsSession(r.Messages)) {
		return "", nil
	}
	verdict, reason := "unverified", "no session verifier is installed"
	if sessionVerifier != nil {
		var err error
		if verdict, reason, err = sessionVerifier(ctx, cfg, r); err != nil {
			return "", fmt.Errorf("verifying %s: %w", r.ID, err)
		}
	}
	if err := s.ClearRecordSignals(ctx, r.ID, curation.SignalVerifier); err != nil {
		return "", err
	}
	err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: curation.SignalVerifier, Name: "task", Value: VerdictValue(verdict), Detail: reason})
	return verdict, err
}

// VerifyReport counts verdicts from VerifySessions.
type VerifyReport struct{ Passed, Failed, Unverified int }

// VerifySessions verifies every undecided session that names a task and has no verdict yet
// for its current revision (a new revision clears the old verdict).
func VerifySessions(ctx context.Context, s *curation.Store, cfg Config) (VerifyReport, error) {
	cfg.Defaults()
	var rep VerifyReport
	recs, err := candidates(ctx, s)
	if err != nil {
		return rep, err
	}
	for _, r := range recs {
		if r.Provenance.TaskID == "" {
			continue
		}
		st, err := Status(ctx, s, r)
		if err != nil {
			return rep, err
		}
		v := st.Verdict
		if v == "" {
			if v, err = verifyRecord(ctx, s, cfg, r); err != nil {
				return rep, err
			}
		}
		switch v {
		case "pass":
			rep.Passed++
		case "fail":
			rep.Failed++
		case "unverified":
			rep.Unverified++
		}
	}
	return rep, nil
}
