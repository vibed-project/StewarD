// Package mcpserver exposes StewarD over the Model Context Protocol: the
// resolve tool and the steward://profile/resolved resource, over stdio and
// streamable HTTP, plus the request_access, propose_update and
// check_outcome tools. See spec/mcp.md.
package mcpserver

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/contracts"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/version"
)

// ResolvedURI is the resource holding the caller's resolved profile.
const ResolvedURI = "steward://profile/resolved"

// HTTP headers (spec/mcp.md). The agent header is a display label only;
// identity comes from the client key in the Authorization header.
const (
	HeaderAgent     = "X-Steward-Agent"
	HeaderWorkspace = "X-Steward-Workspace"
)

// UnknownAgent labels HTTP reads without a valid key or agent header.
const UnknownAgent = "unknown"

const instructions = `StewarD holds the user's own profile: how to talk to them, what they prefer, ` +
	`what outcomes they expect and boundaries you must never cross. Call the resolve tool ` +
	`with a short purpose at the start of a task and follow what it returns; boundaries ` +
	`are hard constraints. Every read is recorded and visible to the user. If the result says ` +
	`the decision is pending or denied, tell the user what it says (it names the key ` +
	`fingerprint to approve) and do not retry in a loop. When you learn something lasting ` +
	`about the user, or an entry is out of date, suggest the change with propose_update; ` +
	`the user decides, nothing changes until they approve. Before you report a task done, ` +
	`check your result against typed expectations with check_outcome.`

//go:embed resolved-view.schema.json
var resolvedViewSchemaJSON []byte

// CallerFunc derives the caller for one request; resolve decides whether
// its key verifies it (ADR-0006).
type CallerFunc func(ss *mcp.ServerSession, extra *mcp.RequestExtra) (identity.Caller, error)

// StdioCaller returns the caller for a stdio server started with
// --agent/--workspace. All requests share one session id generated at
// startup, so the ledger can group a client session's reads.
// key is the client key from the key file; the key must belong to agentID.
func StdioCaller(agentID, workspaceID, key string) CallerFunc {
	sessionID := ulid.Make().String()
	return func(ss *mcp.ServerSession, _ *mcp.RequestExtra) (identity.Caller, error) {
		return identity.Caller{AgentID: agentID, WorkspaceID: workspaceID, Client: clientName(ss),
			SessionID: sessionID, Key: key}, nil
	}
}

// HTTPCaller reads the client key from "Authorization: Bearer", which also
// decides the agent; X-Steward-Agent only labels reads without a valid key.
// The session id is the MCP session id.
func HTTPCaller() CallerFunc {
	return func(ss *mcp.ServerSession, extra *mcp.RequestExtra) (identity.Caller, error) {
		if extra == nil || extra.Header == nil {
			return identity.Caller{}, errors.New("no HTTP headers on request")
		}
		label := extra.Header.Get(HeaderAgent)
		if !profile.ValidID(label) {
			label = UnknownAgent
		}
		key, _ := strings.CutPrefix(extra.Header.Get("Authorization"), "Bearer ")
		return identity.Caller{AgentID: label, AgentFromKey: true, WorkspaceID: extra.Header.Get(HeaderWorkspace),
			Client: clientName(ss), SessionID: ss.ID(), Key: strings.TrimSpace(key)}, nil
	}
}

// HeaderPeer carries the verified SPIFFE ID of the mTLS peer from
// spiffe.PeerHandler to MTLSCaller. PeerHandler replaces whatever the
// client sent; HTTPCaller ignores it (ADR-0021).
const HeaderPeer = "X-Steward-Spiffe-Peer"

// MTLSCaller is HTTPCaller for the mTLS listener: the caller also carries
// the peer's SPIFFE ID, which PeerHandler set from the verified
// certificate. A request without one is refused.
func MTLSCaller() CallerFunc {
	base := HTTPCaller()
	return func(ss *mcp.ServerSession, extra *mcp.RequestExtra) (identity.Caller, error) {
		c, err := base(ss, extra)
		if err != nil {
			return c, err
		}
		if c.Peer = extra.Header.Get(HeaderPeer); c.Peer == "" {
			return identity.Caller{}, errors.New("no verified SPIFFE peer on the request")
		}
		return c, nil
	}
}

func clientName(ss *mcp.ServerSession) string {
	if ss == nil {
		return ""
	}
	if p := ss.InitializeParams(); p != nil && p.ClientInfo != nil {
		return p.ClientInfo.Name
	}
	return ""
}

// ResolveInput is the resolve tool's argument.
type ResolveInput struct {
	Purpose string `json:"purpose"`
}

var resolveInputSchema = &jsonschema.Schema{
	Type:                 "object",
	Required:             []string{"purpose"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	Properties: map[string]*jsonschema.Schema{
		"purpose": {
			Type:        "string",
			MinLength:   jsonschema.Ptr(1),
			MaxLength:   jsonschema.Ptr(256),
			Description: "Why you need the profile now, e.g. \"write release notes\". Recorded in the user's ledger.",
		},
	},
}

// RequestAccessInput is the request_access tool's argument.
type RequestAccessInput struct {
	Categories []string `json:"categories"`
	Reason     string   `json:"reason"`
}

// RequestAccessOutput is the request_access tool's structured result.
type RequestAccessOutput struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	Message   string `json:"message"`
}

func categoryEnum() []any {
	var out []any
	for _, c := range profile.Categories() {
		out = append(out, string(c))
	}
	return out
}

var requestAccessInputSchema = &jsonschema.Schema{
	Type:                 "object",
	Required:             []string{"categories", "reason"},
	AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	Properties: map[string]*jsonschema.Schema{
		"categories": {
			Type:        "array",
			MinItems:    jsonschema.Ptr(1),
			MaxItems:    jsonschema.Ptr(5),
			UniqueItems: true,
			Items:       &jsonschema.Schema{Type: "string", Enum: categoryEnum()},
			Description: "Profile categories you would like to read.",
		},
		"reason": {
			Type:        "string",
			MinLength:   jsonschema.Ptr(1),
			MaxLength:   jsonschema.Ptr(256),
			Description: "Why you need them; shown to the user, who decides.",
		},
	},
}

var requestAccessOutputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"request_id", "status", "message"},
	Properties: map[string]*jsonschema.Schema{
		"request_id": {Type: "string"},
		"status":     {Type: "string", Enum: []any{"open"}},
		"message":    {Type: "string"},
	},
}

// New builds the MCP server. callerFn decides who each request is for.
func New(svc *resolve.Service, props *proposals.Service, callerFn CallerFunc) (*mcp.Server, error) {
	var outSchema jsonschema.Schema
	if err := json.Unmarshal(resolvedViewSchemaJSON, &outSchema); err != nil {
		return nil, fmt.Errorf("mcpserver: resolved view schema: %w", err)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "steward", Title: "StewarD", Version: version.Version},
		&mcp.ServerOptions{Instructions: instructions, Capabilities: &mcp.ServerCapabilities{}})

	mcp.AddTool(s, &mcp.Tool{
		Name:  "resolve",
		Title: "Resolve the user's profile",
		Description: "Returns the user's profile entries that the user has granted you (style, preferences, expectations, " +
			"boundaries, context), merged across scopes. Boundaries are hard constraints. Records the read with your purpose. " +
			"A new client gets nothing until the user approves it; the result then says what the user has to do.",
		InputSchema:  resolveInputSchema,
		OutputSchema: &outSchema,
		// Read-only from the agent's point of view: the only write is the
		// user's own audit record, nothing the agent acts on changes.
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: jsonschema.Ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ResolveInput) (*mcp.CallToolResult, resolve.View, error) {
		caller, err := callerFn(req.Session, req.Extra)
		if err != nil {
			return nil, resolve.View{}, err
		}
		view, err := svc.Resolve(ctx, caller, in.Purpose)
		if err != nil {
			return nil, resolve.View{}, toolErr("resolve", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: Render(view)}}}, view, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:  "request_access",
		Title: "Ask the user for more profile access",
		Description: "Asks the user to let you read more profile categories. Grants nothing by itself: " +
			"the user approves or rejects the request in StewarD. A new request replaces your previous open one.",
		InputSchema:  requestAccessInputSchema,
		OutputSchema: requestAccessOutputSchema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: jsonschema.Ptr(false),
			IdempotentHint: false, OpenWorldHint: jsonschema.Ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RequestAccessInput) (*mcp.CallToolResult, RequestAccessOutput, error) {
		caller, err := callerFn(req.Session, req.Extra)
		if err != nil {
			return nil, RequestAccessOutput{}, err
		}
		r, err := svc.RequestAccess(ctx, caller, in.Categories, in.Reason)
		if err != nil {
			return nil, RequestAccessOutput{}, toolErr("request_access", err)
		}
		out := RequestAccessOutput{RequestID: r.ID, Status: string(r.Status),
			Message: "Your request is waiting for the user. Nothing changes until they approve it; call resolve again afterwards."}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out.Message + " Request id: " + r.ID + "."}}}, out, nil
	})

	addProposeUpdate(s, props, callerFn)
	addCheckOutcome(s, svc, callerFn)

	s.AddResource(&mcp.Resource{
		URI:         ResolvedURI,
		Name:        "profile-resolved",
		Title:       "Resolved profile",
		Description: "The user's profile as it applies to you. Every read is recorded (purpose \"resource:read\").",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		caller, err := callerFn(req.Session, req.Extra)
		if err != nil {
			return nil, err
		}
		view, err := svc.Resolve(ctx, caller, resolve.PurposeResourceRead)
		if err != nil {
			return nil, toolErr("resource", err)
		}
		b, err := json.Marshal(view)
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: ResolvedURI, MIMEType: "application/json", Text: string(b)}}}, nil
	})
	return s, nil
}

// HTTPHandler serves the server over streamable HTTP with the SDK's
// localhost DNS-rebinding protection and cross-origin protection, so a web
// page in the user's browser cannot call it.
func HTTPHandler(s *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{CrossOriginProtection: http.NewCrossOriginProtection()})
}

// SharedHTTPHandler is HTTPHandler for shared mode. The SDK's localhost
// rebinding check is off: api.GuardShared checks every Host against the
// public URL, and behind a local proxy (an ingress sidecar) requests
// arrive on loopback with the public Host.
func SharedHTTPHandler(s *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{CrossOriginProtection: http.NewCrossOriginProtection(), DisableLocalhostProtection: true})
}

var categoryTitles = []struct {
	c     profile.Category
	title string
}{
	{profile.CategoryBoundary, "Boundaries (hard constraints, never cross these)"},
	{profile.CategoryStyle, "Style (how to talk to the user)"},
	{profile.CategoryPreference, "Preferences"},
	{profile.CategoryExpectation, "Expectations (definition of done)"},
	{profile.CategoryContext, "Context"},
}

// Render is the text form of a view, grouped by category in delivery order.
func Render(v resolve.View) string {
	var b strings.Builder
	verified := "unverified"
	if v.IdentityVerified {
		verified = "verified"
	}
	fmt.Fprintf(&b, "User profile from StewarD for agent %q (identity %s, decision %s", v.AgentID, verified, v.Access.Decision)
	if v.Access.KeyFingerprint != "" {
		fmt.Fprintf(&b, ", key %s", identity.FormatFingerprint(v.Access.KeyFingerprint))
	}
	if v.AccessEventID != "" {
		fmt.Fprintf(&b, "). This read is recorded as access event %s.\n", v.AccessEventID)
	} else {
		b.WriteString("). This read is not recorded: no StewarD user owns this key.\n")
	}
	if v.Access.Decision != ledger.DecisionDelivered {
		fmt.Fprintf(&b, "\n%s\n", v.Access.Message)
		return b.String()
	}
	if len(v.Withheld) > 0 {
		groups := make([]string, len(v.Withheld))
		for i, w := range v.Withheld {
			groups[i] = fmt.Sprintf("%s [%s]", w.Category, w.Scope)
		}
		fmt.Fprintf(&b, "\nWithheld by the organization's policy, not shown to you: %s.\n", strings.Join(groups, ", "))
	}
	if len(v.Entries) == 0 {
		if len(v.Withheld) == 0 {
			b.WriteString("\nThe user has not shared any profile entries with you.\n")
		}
		return b.String()
	}
	for _, ct := range categoryTitles {
		first := true
		for _, e := range v.Entries {
			if e.Category != ct.c {
				continue
			}
			if first {
				fmt.Fprintf(&b, "\n%s:\n", ct.title)
				first = false
			}
			scope := e.Scope.String()
			if e.TeamID != "" {
				scope += " " + e.TeamID
			}
			fmt.Fprintf(&b, "- %s [%s] (id %s, version %d)\n", strings.ReplaceAll(e.Value.Text, "\n", "\n  "), scope, e.ID, e.Version)
			if f := renderForm(e); f != "" {
				fmt.Fprintf(&b, "  %s\n", f)
			}
			if len(e.Conflict) > 0 {
				fmt.Fprintf(&b, "  Conflicts with %s from another of the user's teams; the user has not said which applies.\n",
					strings.Join(e.Conflict, ", "))
			}
		}
	}
	b.WriteString("\nTo suggest a change, call propose_update with the entry id and version. " +
		"To check your result against a typed expectation, call check_outcome with its id.\n")
	return b.String()
}

// renderForm describes a typed entry's form in one line (spec/templates.md).
func renderForm(e resolve.Entry) string {
	form, err := contracts.ParseSchema(e.Schema)
	if err != nil || form == nil {
		return ""
	}
	if form.Template == "" {
		s := "form: custom JSON Schema " + compact(form.Custom)
		if e.Category == profile.CategoryExpectation {
			s += "; check_outcome results must match it"
		}
		return s
	}
	s := fmt.Sprintf("form: template %s, data %s", form.Template, compact(e.Value.Data))
	if e.Category == profile.CategoryExpectation {
		s += "; checkable with check_outcome"
	}
	return s
}

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	return b.String()
}
