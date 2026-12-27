//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

// teamEntry is a delivered entry with the M9 fields.
type teamEntry struct {
	ID        string                `json:"id"`
	Scope     string                `json:"scope"`
	Category  string                `json:"category"`
	Value     struct{ Text string } `json:"value"`
	Shadowed  []string              `json:"shadowed"`
	Tightened []string              `json:"tightened"`
	TeamID    string                `json:"team_id"`
	Conflict  []string              `json:"conflict"`
}

// resolveTeams calls resolve and returns the entries by text and the
// text content an agent reads.
func resolveTeams(t *testing.T, ctx context.Context, cs *mcp.ClientSession, purpose string) (map[string]teamEntry, string) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": purpose}})
	if err != nil || res.IsError {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var v struct {
		Access  struct{ Decision string } `json:"access"`
		Entries []teamEntry               `json:"entries"`
	}
	if err := json.Unmarshal(b, &v); err != nil || v.Access.Decision != "delivered" {
		t.Fatalf("resolve view: %v %s", err, b)
	}
	out := map[string]teamEntry{}
	for _, e := range v.Entries {
		out[e.Value.Text] = e
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	return out, text
}

// TestM9SeveralTeams runs the M9 done criteria against the binary in
// shared mode on Postgres (ADR-0023): a user in two teams signs in; her
// agent gets both teams' entries, same-key ones side by side in conflict
// and naming their team; boundaries of both teams arrive, and typed ones
// tighten across teams; her own entry settles the conflict; leaving a
// team at the next sign-in drops its entries and its read access.
func TestM9SeveralTeams(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s := startShared(t)

	// 1. Ada leads platform and is a member of data; Lu leads data.
	adaGroups := []string{"team-platform-leads", "team-data"}
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: adaGroups})
	lu := s.signIn(t, oidcfake.Identity{Subject: "lu", Name: "Lu", Groups: []string{"team-data-leads"}})
	type me struct {
		User struct {
			TeamIDs []string `json:"team_ids"`
			TeamID  *string  `json:"team_id"`
			Roles   []string `json:"roles"`
		} `json:"user"`
	}
	var m me
	if s.call(t, "GET", "/v1/me", ada, nil, &m); fmt.Sprint(m.User.TeamIDs) != "[data platform]" || m.User.TeamID != nil ||
		fmt.Sprint(m.User.Roles) != "[team_admin:platform]" {
		t.Fatalf("ada = %+v", m.User)
	}

	const (
		platTone = "Platform: terse, lead with the result."
		dataTone = "Data: friendly, explain the reasoning."
		platRule = "Platform: no deploys on Fridays."
		dataRule = "Data: never copy production data to laptops."
		platGit  = "Platform: never push to main."
		dataGit  = "Data: never push to main or release branches."
		adaTone  = "Ada: short, but name the trade-offs."
	)
	style := func(text string) map[string]any {
		return map[string]any{"scope": "team", "category": "style", "key": "tone", "value": map[string]any{"text": text}}
	}
	rule := func(key, text string) map[string]any {
		return map[string]any{"scope": "team", "category": "boundary", "key": key, "value": map[string]any{"text": text}}
	}
	git := func(text string, actions ...string) map[string]any {
		return map[string]any{"scope": "team", "category": "boundary", "key": "git", "schema": map[string]any{"template": "forbidden_actions"},
			"value": map[string]any{"text": text, "data": map[string]any{"actions": actions}}}
	}
	s.mustCreate(t, "/v1/teams/platform/entries", ada, style(platTone))
	s.mustCreate(t, "/v1/teams/platform/entries", ada, rule("deploys", platRule))
	s.mustCreate(t, "/v1/teams/platform/entries", ada, git(platGit, "git.push:main"))
	s.mustCreate(t, "/v1/teams/data/entries", lu, style(dataTone))
	s.mustCreate(t, "/v1/teams/data/entries", lu, rule("prod-data", dataRule))
	s.mustCreate(t, "/v1/teams/data/entries", lu, git(dataGit, "git.push:main", "git.push:release/*"))

	// A member reads both teams; she writes only the one she leads.
	if code := s.call(t, "GET", "/v1/teams/data/entries", ada, nil, nil); code != 200 {
		t.Errorf("ada reads data: %d", code)
	}
	if code := s.call(t, "POST", "/v1/teams/data/entries", ada, style("x"), nil); code != 403 {
		t.Errorf("ada writes data: %d", code)
	}

	var key struct {
		Key string `json:"key"`
	}
	if code := s.call(t, "POST", "/v1/agents", ada, map[string]any{"agent_id": "claude-code"}, &key); code != 201 {
		t.Fatalf("ada's key: %d", code)
	}
	agent := httpClient(t, ctx, s.base, key.Key, "claude-code")

	// 2. Both tones, in conflict, each naming its team; boundaries of
	// both; of the two typed git boundaries, the stricter one.
	got, text := resolveTeams(t, ctx, agent, "first task")
	p, d := got[platTone], got[dataTone]
	if p.TeamID != "platform" || d.TeamID != "data" || !slices.Equal(p.Conflict, []string{d.ID}) || !slices.Equal(d.Conflict, []string{p.ID}) {
		t.Errorf("tones: %+v %+v", p, d)
	}
	if _, ok := got[platRule]; !ok {
		t.Errorf("platform boundary missing: %v", got)
	}
	if r, ok := got[dataRule]; !ok || r.Conflict != nil {
		t.Errorf("data boundary: %+v", r)
	}
	if _, ok := got[platGit]; ok || len(got[dataGit].Tightened) != 1 {
		t.Errorf("git boundaries: %+v", got)
	}
	if len(got) != 5 {
		t.Errorf("delivered %d entries: %v", len(got), got)
	}
	for _, want := range []string{"[team platform] (id " + p.ID, "[team data] (id " + d.ID,
		"Conflicts with " + d.ID + " from another of the user's teams"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}

	// 3. Her own entry settles it: it shadows both, and nothing conflicts.
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": adaTone}})
	got, _ = resolveTeams(t, ctx, agent, "second task")
	if o := got[adaTone]; o.Conflict != nil || o.TeamID != "" || len(o.Shadowed) != 2 {
		t.Errorf("own tone: %+v", o)
	}
	if _, ok := got[platTone]; ok {
		t.Error("a shadowed team tone was delivered")
	}

	// 4. She leaves data in the identity provider: at her next sign-in
	// its entries and its read access are gone.
	ada = s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"team-platform-leads"}})
	m = me{}
	if s.call(t, "GET", "/v1/me", ada, nil, &m); fmt.Sprint(m.User.TeamIDs) != "[platform]" || m.User.TeamID == nil || *m.User.TeamID != "platform" {
		t.Errorf("after leaving data: %+v", m.User)
	}
	got, _ = resolveTeams(t, ctx, agent, "third task")
	if _, ok := got[dataRule]; ok || len(got[platGit].Tightened) != 0 {
		t.Errorf("after leaving data: %v", got)
	}
	if _, ok := got[platGit]; !ok {
		t.Errorf("platform's git boundary missing after leaving data: %v", got)
	}
	if code := s.call(t, "GET", "/v1/teams/data/entries", ada, nil, nil); code != 403 {
		t.Errorf("ada reads data after leaving: %d", code)
	}

	// 5. Three reads, one ledger, and it verifies.
	var v struct {
		OK    bool `json:"ok"`
		Count int  `json:"count"`
	}
	if code := s.call(t, "GET", "/v1/ledger/verify", ada, nil, &v); code != 200 || !v.OK || v.Count != 3 {
		t.Errorf("ledger verify: %d %+v", code, v)
	}
}
