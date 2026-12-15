package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
)

// ProposeInput is the propose_update tool's argument (spec/mcp.md).
type ProposeInput struct {
	Kind          string            `json:"kind"`
	TargetEntryID string            `json:"target_entry_id,omitempty"`
	TargetVersion int               `json:"target_version,omitempty"`
	Entry         *store.EntryDraft `json:"entry,omitempty"`
	Reason        string            `json:"reason"`
}

// ProposeOutput is the propose_update tool's structured result. EntryID
// and Version are set when one of the user's approval rules approved the
// proposal at once.
type ProposeOutput struct {
	ProposalID string `json:"proposal_id"`
	Status     string `json:"status"`
	EntryID    string `json:"entry_id,omitempty"`
	Version    int    `json:"version,omitempty"`
	Message    string `json:"message"`
}

// CheckInput is the check_outcome tool's argument.
type CheckInput struct {
	ExpectationID string          `json:"expectation_id"`
	Result        json.RawMessage `json:"result"`
}

var anyJSON = &jsonschema.Schema{}

var entryDraftSchema = &jsonschema.Schema{
	Type:                 "object",
	Required:             []string{"scope", "category", "value"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	Properties: map[string]*jsonschema.Schema{
		"scope": {Type: "string", Description: `"user", "agent:<your agent id>" or "workspace:<your workspace>"; ` +
			`for an update, also the entry's current scope.`},
		"category": {Type: "string", Enum: categoryEnum()},
		"key":      {Type: "string", Description: "Optional stable key, e.g. \"tone\"; entries with the same key override across scopes."},
		"value": {
			Type:                 "object",
			Required:             []string{"text"},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
			Properties: map[string]*jsonschema.Schema{
				"text": {Type: "string", MinLength: jsonschema.Ptr(1), Description: "The statement as the user would say it."},
				"data": anyJSON,
			},
		},
		"schema": {Types: []string{"null", "object"},
			Description: `null for free text, {"template": "checklist" | "forbidden_actions" | "numeric_limit"} or {"json_schema": {...}}.`},
		"sensitivity": {Type: "string", Enum: []any{"public", "normal", "restricted"},
			Description: "Optional. Defaults to \"normal\" for a new entry and to the entry's current sensitivity for an update."},
	},
}

var proposeInputSchema = &jsonschema.Schema{
	Type:                 "object",
	Required:             []string{"kind", "reason"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	Properties: map[string]*jsonschema.Schema{
		"kind":            {Type: "string", Enum: []any{"create", "update", "delete"}},
		"target_entry_id": {Type: "string", Description: "update and delete: the id of the entry, from resolve."},
		"target_version":  {Type: "integer", Minimum: jsonschema.Ptr(1.0), Description: "update and delete: the version you saw, from resolve."},
		"entry":           entryDraftSchema,
		"reason": {Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(proposals.MaxReasonLen),
			Description: "Why you suggest this; shown to the user, who decides."},
	},
}

var proposeOutputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"proposal_id", "status", "message"},
	Properties: map[string]*jsonschema.Schema{
		"proposal_id": {Type: "string"},
		"status":      {Type: "string", Enum: []any{"pending", "approved"}},
		"entry_id":    {Type: "string", Description: "When approved: the entry that was written."},
		"version":     {Type: "integer", Description: "When approved: the entry's new version."},
		"message":     {Type: "string"},
	},
}

var checkInputSchema = &jsonschema.Schema{
	Type:                 "object",
	Required:             []string{"expectation_id", "result"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	Properties: map[string]*jsonschema.Schema{
		"expectation_id": {Type: "string", MinLength: jsonschema.Ptr(1), Description: "The id of a typed expectation, from resolve."},
		"result": {Description: `Your result in the expectation's form, e.g. {"done": ["tests", "docs"]} for a checklist ` +
			`or {"value": 312} for a numeric limit. Only the outcome is recorded, never this result.`},
	},
}

var checkOutputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"outcome", "message"},
	Properties: map[string]*jsonschema.Schema{
		"outcome":     {Type: "string", Enum: []any{"pass", "fail", resolve.OutcomeNotCheckable}},
		"errors":      {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
		"error_count": {Type: "integer", Minimum: jsonschema.Ptr(0.0)},
		"expectation": {
			Type:     "object",
			Required: []string{"id", "version"},
			Properties: map[string]*jsonschema.Schema{
				"id":      {Type: "string"},
				"version": {Type: "integer"},
			},
		},
		"access_event_id": {Type: "string"},
		"message":         {Type: "string"},
	},
}

func addProposeUpdate(s *mcp.Server, props *proposals.Service, callerFn CallerFunc) {
	mcp.AddTool(s, &mcp.Tool{
		Name:  "propose_update",
		Title: "Suggest a change to the user's profile",
		Description: "Suggests creating, changing or deleting a profile entry. Usually changes nothing by itself: the user " +
			"approves (possibly after editing), or rejects it, in StewarD. If the user set a rule that approves suggestions " +
			"like this one, it is approved at once and the result says so. For update and delete, pass the entry id and the " +
			"version you saw in resolve. A new suggestion for the same entry replaces your previous one.",
		InputSchema:  proposeInputSchema,
		OutputSchema: proposeOutputSchema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: jsonschema.Ptr(false),
			IdempotentHint: false, OpenWorldHint: jsonschema.Ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ProposeInput) (*mcp.CallToolResult, ProposeOutput, error) {
		caller, err := callerFn(req.Session, req.Extra)
		if err != nil {
			return nil, ProposeOutput{}, err
		}
		p, err := props.Propose(ctx, caller, proposals.Input{Kind: store.ProposalKind(in.Kind),
			TargetEntryID: in.TargetEntryID, TargetVersion: in.TargetVersion, Draft: in.Entry, Reason: in.Reason})
		if err != nil {
			return nil, ProposeOutput{}, toolErr("propose_update", err)
		}
		out := ProposeOutput{ProposalID: p.ID, Status: string(p.Status),
			Message: "Your suggestion is waiting for the user. Nothing changes until they approve it; call resolve again afterwards."}
		if p.Status == store.ProposalApproved {
			out.EntryID, out.Version = p.ResultEntryID, p.ResultVersion
			out.Message = fmt.Sprintf("Approved by the user's rule: entry %s is now at version %d. "+
				"The user can still undo it; call resolve again to see the profile.", p.ResultEntryID, p.ResultVersion)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Message + " Proposal id: " + p.ID + "."}}}, out, nil
	})
}

func addCheckOutcome(s *mcp.Server, svc *resolve.Service, callerFn CallerFunc) {
	mcp.AddTool(s, &mcp.Tool{
		Name:  "check_outcome",
		Title: "Check a result against the user's expectation",
		Description: "Checks your result against a typed expectation from resolve (a checklist, a numeric limit or a " +
			"custom schema) and tells you what is missing. The user's ledger records which expectation you checked and " +
			"whether it passed, never your result. Free-text expectations return not_checkable.",
		InputSchema:  checkInputSchema,
		OutputSchema: checkOutputSchema,
		// Read-only from the agent's point of view: the only write is the
		// user's own audit record (ADR-0012).
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: jsonschema.Ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CheckInput) (*mcp.CallToolResult, resolve.CheckResult, error) {
		caller, err := callerFn(req.Session, req.Extra)
		if err != nil {
			return nil, resolve.CheckResult{}, err
		}
		r, err := svc.CheckOutcome(ctx, caller, in.ExpectationID, in.Result)
		if err != nil {
			return nil, resolve.CheckResult{}, toolErr("check_outcome", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: RenderCheck(r)}}}, r, nil
	})
}

// RenderCheck is the text form of a check result.
func RenderCheck(r resolve.CheckResult) string {
	if r.Outcome == resolve.OutcomeNotCheckable {
		return "Not checkable. " + r.Message
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Check %s for expectation %s (version %d).", strings.ToUpper(r.Outcome), r.Expectation.ID, r.Expectation.Version)
	if len(r.Errors) > 0 {
		fmt.Fprintf(&b, " %d problem(s):\n", *r.ErrorCount)
		for _, e := range r.Errors {
			fmt.Fprintf(&b, "- %s\n", e)
		}
		if *r.ErrorCount > len(r.Errors) {
			fmt.Fprintf(&b, "- ... and %d more\n", *r.ErrorCount-len(r.Errors))
		}
	} else {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%s Access event %s.\n", r.Message, r.AccessEventID)
	return b.String()
}
