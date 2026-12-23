package jobs

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"t10-finetune/internal/curation"
)

// EstimateLife is how long an estimate may be confirmed.
const EstimateLife = 15 * time.Minute

// tokenKey signs estimate tokens: the module's session key, or a key of this process, so a
// token from another process is refused.
var tokenKey = func() []byte {
	if k, err := base64.StdEncoding.DecodeString(os.Getenv("TUNE_SESSION_KEY")); err == nil && len(k) >= 16 {
		return k
	}
	k := make([]byte, 32)
	rand.Read(k)
	return k
}()

// Token binds a confirmation to the job, its inputs and its estimate.
func Token(j *curation.Job, est curation.JobEstimate) string {
	return tokenWith(tokenKey, j, est)
}

func tokenWith(key []byte, j *curation.Job, est curation.JobEstimate) string {
	sum := sha256.Sum256(j.Inputs)
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s|%x|%.6f|%s", j.ID, sum, est.USD, est.At.UTC().Format(time.RFC3339Nano))
	return hex.EncodeToString(m.Sum(nil))
}

var (
	ErrTokenExpired = errors.New("the estimate expired; start the job again for a new one")
	ErrTokenWrong   = errors.New("this confirmation isn't for this job's current estimate")
	ErrInputsDiffer = errors.New("the inputs changed since the estimate; start the job again for a new estimate")
)

// Confirm queues an awaiting job again once its token and inputs match. It is single-use: the
// job leaves awaiting_confirmation, so the same token is refused after.
func Confirm(ctx context.Context, st *curation.Store, id, token string, inputs json.RawMessage) error {
	j, err := st.Job(ctx, id)
	if err != nil {
		return err
	}
	if j.State != curation.JobAwaiting {
		return fmt.Errorf("job %s is %s: %w", id, j.State, curation.ErrNotPending)
	}
	var est curation.JobEstimate
	json.Unmarshal(j.Estimate, &est)
	if len(inputs) > 0 {
		// The person sends back what they gave, with or without what the job fixed.
		given, err := WithKey(j.Inputs, "fixed", nil)
		if err != nil {
			return err
		}
		if !SameJSONObject(inputs, j.Inputs) && !SameJSONObject(inputs, given) {
			return ErrInputsDiffer
		}
	}
	if time.Since(est.At) > EstimateLife {
		return ErrTokenExpired
	}
	if !hmac.Equal([]byte(token), []byte(Token(j, est))) {
		return ErrTokenWrong
	}
	return st.ConfirmJob(ctx, id, est)
}
