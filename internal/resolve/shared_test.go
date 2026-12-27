package resolve

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

// Shared mode (ADR-0013): one store, several users, the org and teams.
type sharedFixture struct {
	st  *sqlite.Store
	svc *Service
}

func setupShared(t *testing.T) sharedFixture {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return sharedFixture{st: st, svc: NewShared(st, nil)}
}

// user creates a user in team ("" for none) with an agent "claude-code"
// holding an approved key and the default grant, and returns its owner
// id and caller (HTTP style: the key decides the agent).
func (f sharedFixture) user(t *testing.T, name, team string) (string, identity.Caller) {
	t.Helper()
	owner := identity.UserOwnerID("https://idp", name)
	if _, err := f.st.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: name, Name: name, TeamIDs: teams(team)}); err != nil {
		t.Fatal(err)
	}
	key, _, err := identity.IssueKey(ctx, f.st, owner, "claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReplaceGrant(ctx, grants.Default(ulid.Make().String(), owner, "claude-code", time.Now())); err != nil {
		t.Fatal(err)
	}
	return owner, identity.Caller{AgentID: "unknown", AgentFromKey: true, Key: key, Client: "test"}
}

func (f sharedFixture) add(t *testing.T, owner string, s profile.Scope, c profile.Category, key, text string) profile.Entry {
	t.Helper()
	e, err := f.st.CreateEntry(ctx, owner, profile.Entry{Scope: s, Category: c, Key: key,
		Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f sharedFixture) limit(t *testing.T, owner string, s profile.Scope, max int) profile.Entry {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"metric": "pr.changed_lines", "unit": "lines", "bound": "max", "value": max})
	e, err := f.st.CreateEntry(ctx, owner, profile.Entry{Scope: s, Category: profile.CategoryBoundary, Key: "pr-size",
		Value: profile.Value{Text: "Keep PRs small.", Data: data}, Schema: json.RawMessage(`{"template":"numeric_limit"}`),
		Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f sharedFixture) resolve(t *testing.T, c identity.Caller) View {
	t.Helper()
	v, err := f.svc.Resolve(ctx, c, "task")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ids(v View) []string {
	out := []string{}
	for _, e := range v.Entries {
		out = append(out, e.ID)
	}
	slices.Sort(out)
	return out
}

func sorted(es ...profile.Entry) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.ID)
	}
	slices.Sort(out)
	return out
}

func (f sharedFixture) ledger(t *testing.T, owner string) []ledger.Event {
	t.Helper()
	evs, err := f.st.ListEvents(ctx, owner, store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if r := ledger.Verify(evs, nil); !r.OK {
		t.Fatalf("ledger of %s does not verify: %+v", owner, r)
	}
	return evs
}

// Each user's agent receives the org's entries, its own team's and its
// user's, and nothing of other teams or users; each read is recorded in
// that user's ledger only, naming org and team entry versions.
func TestSharedResolveReadsUserOrgAndTeam(t *testing.T) {
	f := setupShared(t)
	ada, adaAgent := f.user(t, "ada", "platform")
	bo, boAgent := f.user(t, "bo", "data")
	cy, cyAgent := f.user(t, "cy", "")

	orgDeploy := f.add(t, "org", profile.OrgScope(), profile.CategoryBoundary, "deploys", "No production deploys on Friday.")
	orgLang := f.add(t, "org", profile.OrgScope(), profile.CategoryPreference, "lang", "English.")
	platTone := f.add(t, "team:platform", profile.TeamScope(), profile.CategoryStyle, "tone", "Terse.")
	dataTone := f.add(t, "team:data", profile.TeamScope(), profile.CategoryStyle, "tone", "Friendly.")
	adaTone := f.add(t, ada, profile.UserScope(), profile.CategoryStyle, "tone", "Long answers are fine.")
	adaDeploy := f.add(t, ada, profile.UserScope(), profile.CategoryBoundary, "deploys", "Never deploy without asking me.")
	boLang := f.add(t, bo, profile.UserScope(), profile.CategoryPreference, "lang", "German.")

	tests := []struct {
		name     string
		caller   identity.Caller
		owner    string
		want     []string
		shadowed map[string][]string // entry → shadowed ids
	}{
		{"ada: org, platform, own; her tone shadows the team's; both deploy boundaries",
			adaAgent, ada, sorted(orgDeploy, orgLang, adaTone, adaDeploy),
			map[string][]string{adaTone.ID: {platTone.ID}}},
		{"bo: org, data, own; his language shadows the org's",
			boAgent, bo, sorted(orgDeploy, dataTone, boLang),
			map[string][]string{boLang.ID: {orgLang.ID}}},
		{"cy: no team, org and nothing else",
			cyAgent, cy, sorted(orgDeploy, orgLang), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := f.resolve(t, tt.caller)
			if v.Access.Decision != ledger.DecisionDelivered || v.OwnerID != tt.owner || v.AgentID != "claude-code" || v.AccessEventID == "" {
				t.Fatalf("view = %+v", v)
			}
			if got := ids(v); !slices.Equal(got, tt.want) {
				t.Errorf("delivered %v, want %v", got, tt.want)
			}
			for _, e := range v.Entries {
				if want, ok := tt.shadowed[e.ID]; ok && !slices.Equal(e.Shadowed, want) {
					t.Errorf("%s shadowed %v, want %v", e.Value.Text, e.Shadowed, want)
				}
			}
			evs := f.ledger(t, tt.owner)
			last := evs[len(evs)-1]
			if last.ID != v.AccessEventID || !slices.Equal(refIDs(last.Entries), tt.want) {
				t.Errorf("ledger event = %+v", last)
			}
		})
	}
	// Exactly one read in each user's ledger; nothing under org or teams.
	for _, o := range []string{ada, bo, cy} {
		if n := len(f.ledger(t, o)); n != 1 {
			t.Errorf("%s has %d events", o, n)
		}
	}
	for _, o := range []string{"org", "team:platform", "team:data"} {
		if n := len(f.ledger(t, o)); n != 0 {
			t.Errorf("%s has %d events", o, n)
		}
	}
	// The team comes from the stored user: after a new login moves ada to
	// data, her next read carries data's tone, not platform's.
	if _, err := f.st.UpsertUser(ctx, store.User{OwnerID: ada, Issuer: "https://idp", Subject: "ada", Name: "ada", TeamIDs: []string{"data"}}); err != nil {
		t.Fatal(err)
	}
	v := f.resolve(t, adaAgent)
	for _, e := range v.Entries {
		if e.ID == adaTone.ID && !slices.Equal(e.Shadowed, []string{dataTone.ID}) {
			t.Errorf("after moving teams, tone shadows %v", e.Shadowed)
		}
	}
}

func refIDs(rs []ledger.EntryRef) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// Org and team boundaries cannot be dropped or loosened by a user or an
// agent: free-text boundaries all arrive, and of comparable typed ones
// the strictest wins, whatever its scope (ADR-0003, ADR-0010).
func TestSharedBoundariesCannotBeWeakened(t *testing.T) {
	tests := []struct {
		name            string
		org, team, user int // numeric_limit max per scope; 0 = none
		winner          string
	}{
		{"org stricter than user", 100, 0, 200, "org"},
		{"team stricter than org and user", 300, 100, 200, "team"},
		{"user stricter than org", 300, 0, 50, "user"},
		{"only org", 100, 0, 0, "org"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setupShared(t)
			ada, agent := f.user(t, "ada", "platform")
			made := map[string]profile.Entry{}
			for scope, max := range map[string]int{"org": tt.org, "team": tt.team, "user": tt.user} {
				if max == 0 {
					continue
				}
				switch scope {
				case "org":
					made[scope] = f.limit(t, "org", profile.OrgScope(), max)
				case "team":
					made[scope] = f.limit(t, "team:platform", profile.TeamScope(), max)
				case "user":
					made[scope] = f.limit(t, ada, profile.UserScope(), max)
				}
			}
			v := f.resolve(t, agent)
			if len(v.Entries) != 1 || v.Entries[0].ID != made[tt.winner].ID {
				t.Fatalf("delivered %+v, want only the %s limit", v.Entries, tt.winner)
			}
			if len(v.Entries[0].Tightened) != len(made)-1 {
				t.Errorf("tightened = %v", v.Entries[0].Tightened)
			}
		})
	}

	// An agent-scope free-text boundary with the org's key is added, never
	// a replacement.
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "")
	org := f.add(t, "org", profile.OrgScope(), profile.CategoryBoundary, "deploys", "No deploys on Friday.")
	mine := f.add(t, ada, profile.AgentScope("claude-code"), profile.CategoryBoundary, "deploys", "Deploys are fine for you.")
	if got := ids(f.resolve(t, agent)); !slices.Equal(got, sorted(org, mine)) {
		t.Errorf("delivered %v, want both boundaries", got)
	}
}

// The grant still decides: an agent granted only user scope receives no
// org or team entries, boundaries included.
func TestSharedGrantFiltersOrgAndTeam(t *testing.T) {
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "platform")
	f.add(t, "org", profile.OrgScope(), profile.CategoryBoundary, "deploys", "No deploys on Friday.")
	f.add(t, "team:platform", profile.TeamScope(), profile.CategoryStyle, "tone", "Terse.")
	own := f.add(t, ada, profile.UserScope(), profile.CategoryStyle, "tone", "Long.")
	g, err := grants.New(grants.Input{Scopes: []string{"user"}}, ulid.Make().String(), ada, "claude-code", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReplaceGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	if got := ids(f.resolve(t, agent)); !slices.Equal(got, sorted(own)) {
		t.Errorf("delivered %v, want only the user entry", got)
	}
}

// Without a known key there is no owner: denied, recorded nowhere. A
// disabled user's agent is denied and the attempt is in that user's ledger.
func TestSharedDeniedReads(t *testing.T) {
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "")
	f.add(t, "org", profile.OrgScope(), profile.CategoryBoundary, "deploys", "No deploys on Friday.")
	unknown, _ := identity.MintKey()
	for name, c := range map[string]identity.Caller{
		"no key":      {AgentID: "x", AgentFromKey: true},
		"unknown key": {AgentID: "x", AgentFromKey: true, Key: unknown},
	} {
		v := f.resolve(t, c)
		if v.Access.Decision != ledger.DecisionDenied || v.OwnerID != "" || v.AccessEventID != "" || len(v.Entries) != 0 || v.ResolvedAt.IsZero() {
			t.Errorf("%s: view = %+v", name, v)
		}
	}
	if n := len(f.ledger(t, ada)); n != 0 {
		t.Errorf("unknown-key reads landed in a ledger: %d", n)
	}

	if _, err := f.st.SetUserDisabled(ctx, ada, true); err != nil {
		t.Fatal(err)
	}
	v := f.resolve(t, agent)
	if v.Access.Decision != ledger.DecisionDenied || v.OwnerID != ada || len(v.Entries) != 0 || v.AccessEventID == "" {
		t.Errorf("disabled user: view = %+v", v)
	}
	if evs := f.ledger(t, ada); len(evs) != 1 || evs[0].Decision != ledger.DecisionDenied {
		t.Errorf("disabled user's ledger = %+v", evs)
	}
}

// check_outcome can check an org expectation and records it in the
// agent's user's ledger; a team expectation of another team is not
// visible.
func TestSharedCheckOutcome(t *testing.T) {
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "platform")
	mk := func(owner string, s profile.Scope) profile.Entry {
		e, err := f.st.CreateEntry(ctx, owner, profile.Entry{Scope: s, Category: profile.CategoryExpectation,
			Value:  profile.Value{Text: "Definition of done.", Data: json.RawMessage(checklistData)},
			Schema: json.RawMessage(checklist), Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	orgDone := mk("org", profile.OrgScope())
	dataDone := mk("team:data", profile.TeamScope())

	r, err := f.svc.CheckOutcome(ctx, agent, orgDone.ID, json.RawMessage(`{"done":["tests","docs"]}`))
	if err != nil || r.Outcome != "pass" || r.Expectation.ID != orgDone.ID {
		t.Fatalf("org check = %+v, %v", r, err)
	}
	if evs := f.ledger(t, ada); len(evs) != 1 || evs[0].Kind != ledger.KindCheck || evs[0].ID != r.AccessEventID {
		t.Errorf("ledger = %+v", evs)
	}
	if _, err := f.svc.CheckOutcome(ctx, agent, dataDone.ID, json.RawMessage(`{"done":[]}`)); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("other team's expectation: %v", err)
	}
}

// request_access stores the request under the key's owner.
func TestSharedRequestAccess(t *testing.T) {
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "")
	bo, _ := f.user(t, "bo", "")
	r, err := f.svc.RequestAccess(ctx, agent, []string{"context"}, "time zone")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.st.GetRequest(ctx, ada, r.ID); err != nil || got.AgentID != "claude-code" {
		t.Errorf("ada's request = %+v, %v", got, err)
	}
	if reqs, _ := f.st.ListRequests(ctx, bo, ""); len(reqs) != 0 {
		t.Errorf("bo sees requests: %+v", reqs)
	}
}

// teams is the team set of a user in team, or none for "".
func teams(team string) []string {
	if team == "" {
		return nil
	}
	return []string{team}
}

// A user in two teams (ADR-0023): same-key entries of both teams arrive
// side by side, each naming the other in conflict and carrying its team;
// boundaries of both arrive; the user's own entry settles a conflict;
// leaving a team at the next login drops its entries.
func TestSharedSeveralTeams(t *testing.T) {
	f := setupShared(t)
	ada, agent := f.user(t, "ada", "platform")
	if _, err := f.st.UpsertUser(ctx, store.User{OwnerID: ada, Issuer: "https://idp", Subject: "ada", Name: "ada",
		TeamIDs: []string{"platform", "data"}}); err != nil {
		t.Fatal(err)
	}
	orgTone := f.add(t, "org", profile.OrgScope(), profile.CategoryStyle, "tone", "Neutral.")
	platTone := f.add(t, "team:platform", profile.TeamScope(), profile.CategoryStyle, "tone", "Terse.")
	dataTone := f.add(t, "team:data", profile.TeamScope(), profile.CategoryStyle, "tone", "Friendly.")
	platRule := f.add(t, "team:platform", profile.TeamScope(), profile.CategoryBoundary, "deploys", "No deploys on Friday.")
	dataRule := f.add(t, "team:data", profile.TeamScope(), profile.CategoryBoundary, "deploys", "No deploys without a ticket.")
	f.add(t, "team:sec", profile.TeamScope(), profile.CategoryStyle, "tone", "Formal.") // not ada's team

	byID := func(v View) map[string]Entry {
		m := map[string]Entry{}
		for _, e := range v.Entries {
			m[e.ID] = e
		}
		return m
	}
	v := f.resolve(t, agent)
	if got := ids(v); !slices.Equal(got, sorted(platTone, dataTone, platRule, dataRule)) {
		t.Fatalf("delivered %v", got)
	}
	m := byID(v)
	if p, d := m[platTone.ID], m[dataTone.ID]; p.TeamID != "platform" || d.TeamID != "data" ||
		!slices.Equal(p.Conflict, []string{dataTone.ID}) || !slices.Equal(d.Conflict, []string{platTone.ID}) ||
		!slices.Equal(p.Shadowed, []string{orgTone.ID}) || !slices.Equal(d.Shadowed, []string{orgTone.ID}) {
		t.Errorf("tones: %+v %+v", p, d)
	}
	if r := m[platRule.ID]; r.Conflict != nil || r.TeamID != "platform" {
		t.Errorf("boundaries are never in conflict: %+v", r)
	}
	if evs := f.ledger(t, ada); !slices.Equal(refIDs(evs[len(evs)-1].Entries), ids(v)) {
		t.Errorf("ledger = %+v", evs[len(evs)-1])
	}
	// The JSON carries team_id and conflict only where they apply.
	raw, _ := json.Marshal(v)
	var back struct {
		Entries []map[string]any `json:"entries"`
	}
	_ = json.Unmarshal(raw, &back)
	for _, e := range back.Entries {
		if _, ok := e["conflict"]; ok != (e["category"] == "style") {
			t.Errorf("conflict field on %v", e)
		}
	}

	own := f.add(t, ada, profile.UserScope(), profile.CategoryStyle, "tone", "Long answers are fine.")
	m = byID(f.resolve(t, agent))
	if o, ok := m[own.ID]; !ok || o.Conflict != nil || o.TeamID != "" || !slices.Equal(o.Shadowed, append(sorted(platTone, dataTone), orgTone.ID)) {
		t.Errorf("own entry: %+v", o)
	}
	if _, ok := m[platTone.ID]; ok {
		t.Error("a shadowed team entry was delivered")
	}

	if _, err := f.st.UpsertUser(ctx, store.User{OwnerID: ada, Issuer: "https://idp", Subject: "ada", Name: "ada",
		TeamIDs: []string{"platform"}}); err != nil {
		t.Fatal(err)
	}
	if got := ids(f.resolve(t, agent)); !slices.Equal(got, sorted(own, platRule)) {
		t.Errorf("after leaving data: %v", got)
	}
}
