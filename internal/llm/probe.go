package llm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"t10-finetune/internal/httpx"
)

// Whether model access works, found without a call that costs money: the endpoint ForModule
// would use is asked for its model list, with the same credentials.

// Access states.
const (
	AccessAvailable     = "available"
	AccessRefused       = "refused"        // the endpoint rejected the credentials
	AccessUnreachable   = "unreachable"    // no answer
	AccessNotConfigured = "not_configured" // no endpoint, or a direct endpoint without its key
)

// Modes.
const (
	ModeDirect  = "direct"
	ModeGateway = "gateway"
)

// ProbeResult is what a probe found. It never holds a credential or an address.
type ProbeResult struct {
	State   string    `json:"state"`
	Mode    string    `json:"mode"`
	Missing []string  `json:"missing,omitempty"` // settings that aren't set, by name
	At      time.Time `json:"checked_at"`
	// FromCall is set when a real call, not the probe, found the state.
	FromCall bool `json:"from_call,omitempty"`
}

// ProbeTimeout is how long a probe waits for an answer.
var ProbeTimeout = 5 * time.Second

// Probe checks the endpoint ForModule would use.
func Probe(ctx context.Context, tokens TokenFunc) ProbeResult {
	res := ProbeResult{Mode: ModeGateway, At: time.Now().UTC()}
	var c *httpx.Client
	if base, key := os.Getenv("FT_LLM_BASE_URL"), os.Getenv("FT_LLM_API_KEY"); base != "" || key != "" {
		res.Mode = ModeDirect
		if base == "" {
			res.Missing = append(res.Missing, "FT_LLM_BASE_URL")
		}
		if key == "" {
			res.Missing = append(res.Missing, "FT_LLM_API_KEY")
		}
		if len(res.Missing) > 0 {
			res.State = AccessNotConfigured
			return res
		}
		c = httpx.New(base, key)
	} else {
		url := os.Getenv("TUNE_LLM_URL")
		if url == "" {
			res.State, res.Missing = AccessNotConfigured, []string{"TUNE_LLM_URL"}
			return res
		}
		c = httpx.New(url, "")
		c.TokenSource = tokens
	}
	c.MaxRetries = 0
	c.HTTP = &http.Client{Timeout: ProbeTimeout}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	res.State = AccessState(c.Do(ctx, http.MethodGet, "/models", nil, nil, httpx.Opts{NoRetry: true}))
	return res
}

// AccessState is what a call's outcome says about model access: refused for 401 or 403,
// unreachable without an answer, available otherwise. An endpoint without a model list (404,
// 405) or another error still answered, so the credentials aren't known to be bad.
func AccessState(err error) string {
	if err == nil {
		return AccessAvailable
	}
	var he *httpx.Error
	if errors.As(err, &he) {
		if he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden {
			return AccessRefused
		}
		return AccessAvailable
	}
	return AccessUnreachable
}
