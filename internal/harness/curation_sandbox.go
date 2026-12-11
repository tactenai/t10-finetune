package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/agent"
	"t10-finetune/internal/curation"
)

// SandboxAgentName is how rollouts appear in a sandbox store's audit trail.
const SandboxAgentName = "sandbox"

// openCuration serves the curation MCP tools in-process over a private copy of the fixture
// store. The model sees exactly the tools an external agent gets from `ft agent mcp`, and
// nothing it does can reach the user's own store.
func openCuration(ctx context.Context, c SandboxConfig) (Sandbox, error) {
	fixture, err := fixtureStore(ctx, abs(c.Fixture))
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: fixture: %w", c.Name, err)
	}
	dir, err := os.MkdirTemp("", "ft-curation-sandbox-")
	if err != nil {
		return nil, err
	}
	copyPath := filepath.Join(dir, "sandbox.db")
	if err := curation.CopyStore(ctx, fixture, copyPath); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("sandbox %s: copying fixture: %w", c.Name, err)
	}
	store, err := curation.Open(copyPath)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	server := (&agent.MCPServer{Store: store, As: SandboxAgentName}).Server()
	serverT, clientT := mcp.NewInMemoryTransports()
	sctx, stop := context.WithCancel(context.Background())
	ss, err := server.Connect(sctx, serverT, nil)
	if err != nil {
		stop()
		store.Close()
		os.RemoveAll(dir)
		return nil, err
	}
	sb, err := newMCPSandbox(ctx, clientT, c.InspectTools, func() error {
		ss.Close()
		stop()
		store.Close()
		return os.RemoveAll(dir)
	})
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", c.Name, err)
	}
	initial := map[string]curation.State{}
	recs, err := store.List(ctx, curation.Filter{})
	if err != nil {
		sb.Close()
		return nil, err
	}
	for _, r := range recs {
		initial[r.ID] = r.State
	}
	return &curationSandbox{mcpSandbox: sb, Store: store, Path: copyPath, Initial: initial}, nil
}

// curationSandbox also exposes its private store, read-only by convention, for verifiers.
type curationSandbox struct {
	*mcpSandbox
	Store   *curation.Store
	Path    string
	Initial map[string]curation.State // record states when the sandbox opened
}

// CurationStore returns the private store of a curation sandbox, for verifiers.
func CurationStore(sb Sandbox) (*curation.Store, bool) {
	c, ok := sb.(*curationSandbox)
	if !ok {
		return nil, false
	}
	return c.Store, true
}

// FixtureRecord is one line of a JSONL curation fixture.
type FixtureRecord struct {
	Category string             `json:"category"`
	State    curation.State     `json:"state"`           // default draft
	Flags    []string           `json:"flags,omitempty"` // e.g. "rule:answer_too_short"
	Messages []curation.Message `json:"messages"`
}

var (
	fixtureMu    sync.Mutex
	fixtureCache = map[string]string{} // jsonl path + mtime -> built store path
)

// fixtureStore returns a store file for a fixture: the path itself for a .db store, or a
// store built once (per process) from a .jsonl fixture of records with states and flags.
func fixtureStore(ctx context.Context, path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(path, ".jsonl") {
		return path, nil
	}
	key := fmt.Sprintf("%s@%d", path, st.ModTime().UnixNano())
	fixtureMu.Lock()
	defer fixtureMu.Unlock()
	if p, ok := fixtureCache[key]; ok {
		return p, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "ft-fixture-")
	if err != nil {
		return "", err
	}
	dbPath := filepath.Join(dir, "fixture.db")
	s, err := curation.Open(dbPath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	sys := curation.Author{Name: "fixture", Kind: curation.System}
	reviewer := curation.Author{Name: "fixture-reviewer", Kind: curation.Human}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var fr FixtureRecord
		if err := json.Unmarshal([]byte(line), &fr); err != nil {
			return "", fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		// A fixed id per line keeps record ids the same across processes, so recorded sessions
		// replay against a rebuilt fixture.
		sum := sha256.Sum256([]byte(strings.TrimSpace(line)))
		r, err := s.CreateRecord(ctx, sys, curation.NewRecord{ID: "r_fx" + hex.EncodeToString(sum[:])[:14], Messages: fr.Messages, Category: fr.Category,
			Provenance: curation.Provenance{Origin: curation.OriginImport, SourceRef: fmt.Sprintf("%s:%d", filepath.Base(path), i+1)}})
		if err != nil {
			return "", fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		for _, f := range fr.Flags {
			kind, name, ok := strings.Cut(f, ":")
			if !ok {
				return "", fmt.Errorf("%s:%d: flag %q should be kind:name", path, i+1, f)
			}
			if err := s.PutSignal(ctx, curation.Signal{RecordID: r.ID, Kind: kind, Name: name, Detail: "fixture"}); err != nil {
				return "", err
			}
		}
		switch fr.State {
		case "", curation.StateDraft:
		case curation.StateNeedsReview, curation.StateApproved, curation.StateRejected, curation.StateNeedsChanges:
			if err := s.SetState(ctx, sys, r.ID, curation.StateNeedsReview, "fixture"); err != nil {
				return "", err
			}
			if fr.State != curation.StateNeedsReview {
				reason := "fixture"
				if err := s.SetState(ctx, reviewer, r.ID, fr.State, reason); err != nil {
					return "", fmt.Errorf("%s:%d: %w", path, i+1, err)
				}
			}
		default:
			return "", fmt.Errorf("%s:%d: unknown state %q", path, i+1, fr.State)
		}
	}
	fixtureCache[key] = dbPath
	return dbPath, nil
}
