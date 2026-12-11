package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"t10-finetune/internal/curation"
	"t10-finetune/internal/quality"
)

// MCPServer exposes the curation store to external coding agents (e.g. Claude Code) under
// the same rules as the built-in agent: they can read records and create proposals, drafts
// and guideline suggestions, but there is no tool to apply an edit, accept a proposal, or
// approve or reject a record. Those stay with reviewers in the app or CLI.
type MCPServer struct {
	Store *curation.Store
	// As names the connecting agent in the audit trail ("agent:mcp:<As>").
	As string
	// Agent, when set, adds tools that use the configured model (instruction-based edits,
	// bulk runs). Without it, external agents write proposals themselves.
	Agent *Agent
	// Project names the one project this server serves (reported in the server info).
	Project string
}

func (m *MCPServer) author() curation.Author {
	name := m.As
	if name == "" {
		name = "client"
	}
	return curation.Author{Name: "agent:mcp:" + name, Kind: curation.Agent}
}

// Tool inputs and outputs.
type (
	ListRecordsIn struct {
		State    string `json:"state,omitempty" jsonschema:"draft, needs_review, approved, rejected or needs_changes (default needs_review)"`
		Category string `json:"category,omitempty" jsonschema:"only this category"`
		Origin   string `json:"origin,omitempty" jsonschema:"import, synthetic, document, distilled, manual, variant"`
		Limit    int    `json:"limit,omitempty" jsonschema:"maximum records to return (default 50)"`
	}
	RecordSummary struct {
		ID       string   `json:"id"`
		State    string   `json:"state"`
		Category string   `json:"category,omitempty"`
		Origin   string   `json:"origin"`
		Question string   `json:"question"`
		Score    float64  `json:"score,omitempty"`
		Flags    []string `json:"flags,omitempty"`
	}
	ListRecordsOut struct {
		Records []RecordSummary `json:"records"`
	}
	GetRecordIn struct {
		ID string `json:"id" jsonschema:"record id"`
	}
	GetRecordOut struct {
		Record     *curation.Record     `json:"record"`
		Flags      []string             `json:"flags,omitempty"`
		Score      float64              `json:"score,omitempty"`
		Rationale  string               `json:"judge_rationale,omitempty"`
		Proposals  []*curation.Proposal `json:"pending_proposals,omitempty"`
		Guidelines string               `json:"guidelines,omitempty"`
	}
	ProposeEditIn struct {
		RecordID    string             `json:"record_id" jsonschema:"record to change"`
		BaseRev     int64              `json:"base_revision,omitempty" jsonschema:"revision you edited (from get_record); defaults to the current one"`
		Messages    []curation.Message `json:"messages" jsonschema:"the full new message list"`
		Explanation string             `json:"explanation" jsonschema:"one sentence on what you changed and why"`
	}
	ProposalOut struct {
		ProposalID int64  `json:"proposal_id"`
		Status     string `json:"status"`
		Note       string `json:"note"`
	}
	InstructIn struct {
		RecordID    string `json:"record_id"`
		Instruction string `json:"instruction" jsonschema:"what to change, in plain language"`
	}
	BulkIn struct {
		RecordIDs   []string `json:"record_ids" jsonschema:"records to transform"`
		Instruction string   `json:"instruction"`
		Preview     int      `json:"preview,omitempty" jsonschema:"run only this many first so a reviewer can check (default 5)"`
	}
	BulkOut struct {
		BatchID   string            `json:"batch_id"`
		Proposed  int               `json:"proposed"`
		NoChange  int               `json:"no_change"`
		Remaining int               `json:"remaining"`
		Failed    map[string]string `json:"failed,omitempty"`
		Note      string            `json:"note"`
	}
	CreateDraftIn struct {
		Messages  []curation.Message `json:"messages"`
		Category  string             `json:"category,omitempty"`
		ParentIDs []string           `json:"parent_ids,omitempty" jsonschema:"records this one is derived from"`
	}
	CreateDraftOut struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	SuggestIn struct {
		Addition string `json:"addition" jsonschema:"one guideline rule"`
		Evidence string `json:"evidence,omitempty" jsonschema:"which corrections or records show the need"`
	}
	SuggestOut struct {
		SuggestionID int64  `json:"suggestion_id"`
		Note         string `json:"note"`
	}
	ListProposalsIn struct {
		RecordID string `json:"record_id,omitempty"`
		BatchID  string `json:"batch_id,omitempty"`
		Status   string `json:"status,omitempty" jsonschema:"pending, accepted, rejected or stale"`
	}
	ListProposalsOut struct {
		Proposals []*curation.Proposal `json:"proposals"`
	}
)

const reviewNote = "Stored as a proposal. A reviewer must accept it in the review app before anything changes."

// Server builds the MCP server.
func (m *MCPServer) Server() *mcp.Server {
	info := &mcp.Implementation{Name: "ft-curation", Version: "0.1.0", Title: "ft curation"}
	where := "the curation store"
	if m.Project != "" {
		info.Title = "ft curation · project " + m.Project
		where = "project " + m.Project + "'s curation store (one project only: records, guidelines and proposals of other projects are not reachable here)"
	}
	s := mcp.NewServer(info, &mcp.ServerOptions{
		Instructions: "Tools for improving fine-tuning data in " + where + ". You can read records and propose edits, " +
			"drafts and guideline additions. You cannot apply edits, accept proposals, or approve or reject records: reviewers do that.",
	})
	mcp.AddTool(s, &mcp.Tool{Name: "list_records", Description: "List curation records by state, category or origin."}, m.listRecords)
	mcp.AddTool(s, &mcp.Tool{Name: "get_record", Description: "Get a record's messages, provenance, automatic flags, judge score, pending proposals and the current reviewer guidelines."}, m.getRecord)
	mcp.AddTool(s, &mcp.Tool{Name: "propose_edit", Description: "Propose a new version of a record's messages. Creates a pending proposal; the record does not change until a reviewer accepts it."}, m.proposeEdit)
	mcp.AddTool(s, &mcp.Tool{Name: "create_draft", Description: "Add a new draft record (for example a variant of an approved record). Drafts go through quality checks and expert review."}, m.createDraft)
	mcp.AddTool(s, &mcp.Tool{Name: "suggest_guideline", Description: "Suggest an addition to the reviewer guidelines. It takes effect only if a reviewer accepts it."}, m.suggest)
	mcp.AddTool(s, &mcp.Tool{Name: "list_proposals", Description: "List proposals by record, batch or status."}, m.listProposals)
	if m.Agent != nil {
		mcp.AddTool(s, &mcp.Tool{Name: "agent_propose", Description: "Ask the project's configured model to apply a plain-language instruction to one record, as a proposal."}, m.agentPropose)
		mcp.AddTool(s, &mcp.Tool{Name: "agent_bulk", Description: "Run one instruction over many records with the configured model. Runs a preview first; returns a batch id reviewers can accept or reject in bulk."}, m.agentBulk)
	}
	return s
}

func (m *MCPServer) listRecords(ctx context.Context, _ *mcp.CallToolRequest, in ListRecordsIn) (*mcp.CallToolResult, ListRecordsOut, error) {
	st := curation.State(in.State)
	if st == "" {
		st = curation.StateNeedsReview
	}
	if !st.Valid() {
		return nil, ListRecordsOut{}, fmt.Errorf("unknown state %q", in.State)
	}
	limit := in.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	recs, err := m.Store.List(ctx, curation.Filter{States: []curation.State{st}, Category: in.Category, Origin: curation.Origin(in.Origin), Limit: limit})
	if err != nil {
		return nil, ListRecordsOut{}, err
	}
	out := ListRecordsOut{Records: []RecordSummary{}}
	for _, r := range recs {
		stt, err := quality.Status(ctx, m.Store, r)
		if err != nil {
			return nil, out, err
		}
		q := ""
		for _, msg := range r.Messages {
			if msg.Role == "user" {
				q = oneLine(msg.Content, 160)
				break
			}
		}
		out.Records = append(out.Records, RecordSummary{ID: r.ID, State: string(r.State), Category: r.Category, Origin: string(r.Provenance.Origin), Question: q, Score: stt.Score, Flags: stt.Flags})
	}
	return nil, out, nil
}

func (m *MCPServer) getRecord(ctx context.Context, _ *mcp.CallToolRequest, in GetRecordIn) (*mcp.CallToolResult, GetRecordOut, error) {
	r, err := m.Store.Get(ctx, in.ID)
	if err != nil {
		return nil, GetRecordOut{}, err
	}
	st, err := quality.Status(ctx, m.Store, r)
	if err != nil {
		return nil, GetRecordOut{}, err
	}
	props, err := m.Store.Proposals(ctx, curation.ProposalFilter{RecordID: r.ID, Status: curation.ProposalPending})
	if err != nil {
		return nil, GetRecordOut{}, err
	}
	out := GetRecordOut{Record: r, Flags: st.Flags, Score: st.Score, Rationale: st.Rationale, Proposals: props}
	if g, err := m.Store.CurrentGuideline(ctx, curation.GuidelineReview); err == nil {
		out.Guidelines = g.Body
	}
	return nil, out, nil
}

func (m *MCPServer) proposeEdit(ctx context.Context, _ *mcp.CallToolRequest, in ProposeEditIn) (*mcp.CallToolResult, ProposalOut, error) {
	p, err := m.Store.CreateProposal(ctx, m.author(), curation.ProposalInput{RecordID: in.RecordID, BaseRev: in.BaseRev, Messages: in.Messages, Explanation: in.Explanation})
	if err != nil {
		return nil, ProposalOut{}, err
	}
	note := reviewNote
	if p.Status == curation.ProposalStale {
		note = "The record changed after the revision you edited, so this proposal is stale and cannot be accepted. Call get_record and propose again."
	}
	return nil, ProposalOut{ProposalID: p.ID, Status: string(p.Status), Note: note}, nil
}

func (m *MCPServer) createDraft(ctx context.Context, _ *mcp.CallToolRequest, in CreateDraftIn) (*mcp.CallToolResult, CreateDraftOut, error) {
	origin := curation.OriginManual
	if len(in.ParentIDs) > 0 {
		origin = curation.OriginVariant
		for _, id := range in.ParentIDs {
			if _, err := m.Store.Get(ctx, id); err != nil {
				return nil, CreateDraftOut{}, err
			}
		}
	}
	r, err := m.Store.CreateRecord(ctx, m.author(), curation.NewRecord{Messages: in.Messages, Category: in.Category,
		Provenance: curation.Provenance{Origin: origin, ParentIDs: in.ParentIDs, Model: m.author().Name}})
	if err != nil {
		return nil, CreateDraftOut{}, err
	}
	return nil, CreateDraftOut{ID: r.ID, Note: "Added as a draft. It will go through quality checks and expert review."}, nil
}

func (m *MCPServer) suggest(ctx context.Context, _ *mcp.CallToolRequest, in SuggestIn) (*mcp.CallToolResult, SuggestOut, error) {
	g, err := m.Store.SuggestGuideline(ctx, m.author(), curation.GuidelineReview, in.Addition, in.Evidence)
	if err != nil {
		return nil, SuggestOut{}, err
	}
	return nil, SuggestOut{SuggestionID: g.ID, Note: "Pending. A reviewer must accept it before it becomes part of the guidelines."}, nil
}

func (m *MCPServer) listProposals(ctx context.Context, _ *mcp.CallToolRequest, in ListProposalsIn) (*mcp.CallToolResult, ListProposalsOut, error) {
	ps, err := m.Store.Proposals(ctx, curation.ProposalFilter{RecordID: in.RecordID, BatchID: in.BatchID, Status: curation.ProposalStatus(in.Status)})
	if ps == nil {
		ps = []*curation.Proposal{}
	}
	return nil, ListProposalsOut{Proposals: ps}, err
}

func (m *MCPServer) agentPropose(ctx context.Context, _ *mcp.CallToolRequest, in InstructIn) (*mcp.CallToolResult, ProposalOut, error) {
	p, err := m.Agent.Propose(ctx, in.RecordID, in.Instruction)
	if err != nil {
		return nil, ProposalOut{}, err
	}
	return nil, ProposalOut{ProposalID: p.ID, Status: string(p.Status), Note: reviewNote}, nil
}

func (m *MCPServer) agentBulk(ctx context.Context, _ *mcp.CallToolRequest, in BulkIn) (*mcp.CallToolResult, BulkOut, error) {
	preview := in.Preview
	if preview <= 0 {
		preview = 5
	}
	res, err := m.Agent.StartBulk(ctx, m.author(), in.Instruction, in.RecordIDs, preview)
	if err != nil {
		if errors.Is(err, ErrCannotDecide) {
			return nil, BulkOut{}, err
		}
		return nil, BulkOut{}, err
	}
	return nil, BulkOut{BatchID: res.Batch.ID, Proposed: res.Proposed, NoChange: res.NoChange, Remaining: res.Remaining, Failed: res.Failed,
		Note: fmt.Sprintf("Preview done. A reviewer checks batch %s in the review app, then runs `ft agent bulk continue %s` for the rest.", res.Batch.ID, res.Batch.ID)}, nil
}
