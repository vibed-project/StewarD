package api

import (
	"net/http"
	"testing"

	"github.com/vibed-project/StewarD/internal/identity"
)

type ruleBody struct {
	ID          string   `json:"id"`
	OwnerID     string   `json:"owner_id"`
	AgentID     string   `json:"agent_id"`
	Kinds       []string `json:"kinds"`
	Categories  []string `json:"categories"`
	Scopes      []string `json:"scopes"`
	DailyCap    int      `json:"daily_cap"`
	ExpiresAt   *string  `json:"expires_at"`
	RevokedAt   *string  `json:"revoked_at"`
	Active      bool     `json:"active"`
	Approved24h int      `json:"approved_24h"`
	LastUsedAt  *string  `json:"last_used_at"`
}

func TestRulesEndpoints(t *testing.T) {
	e := setup(t)
	in := map[string]any{"agent_id": "codex", "kinds": []string{"update", "create"}, "categories": []string{"preference", "style"},
		"scopes": []string{"agent"}}
	var eb errBody
	if code := e.do("POST", "/v1/rules", in, &eb); code != http.StatusNotFound || eb.Error.Code != "not_found" {
		t.Fatalf("rule for an unknown agent: %d %+v", code, eb)
	}
	if _, _, err := identity.IssueKey(ctx, e.st, "local", "codex", ""); err != nil {
		t.Fatal(err)
	}
	var r1 ruleBody
	if code := e.do("POST", "/v1/rules", in, &r1); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if !r1.Active || r1.DailyCap != 10 || r1.OwnerID != "local" || len(r1.Kinds) != 2 || r1.Kinds[0] != "create" ||
		r1.Categories[0] != "style" || r1.ExpiresAt != nil || r1.RevokedAt != nil || r1.LastUsedAt != nil {
		t.Errorf("created = %+v", r1)
	}

	for name, body := range map[string]map[string]any{
		"delete":    {"agent_id": "codex", "kinds": []string{"delete"}, "categories": []string{"style"}, "scopes": []string{"agent"}},
		"boundary":  {"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"boundary"}, "scopes": []string{"agent"}},
		"org scope": {"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"org"}},
		"cap 51":    {"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"agent"}, "daily_cap": 51},
		"no kinds":  {"agent_id": "codex", "categories": []string{"style"}, "scopes": []string{"agent"}},
		"past":      {"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"agent"}, "expires_at": "2020-01-01T00:00:00Z"},
		"unknown":   {"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"agent"}, "restricted": true},
		"bad agent": {"agent_id": "*", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"agent"}},
	} {
		var eb errBody
		if code := e.do("POST", "/v1/rules", body, &eb); code != http.StatusBadRequest || eb.Error.Code != "invalid" {
			t.Errorf("%s: %d %+v", name, code, eb)
		}
	}

	var r2 ruleBody
	in["daily_cap"], in["scopes"] = 3, []string{"user", "workspace:*"}
	if code := e.do("POST", "/v1/rules", in, &r2); code != http.StatusCreated || r2.DailyCap != 3 || r2.Scopes[0] != "workspace:*" {
		t.Fatalf("replace: %d %+v", code, r2)
	}
	var list struct{ Rules []ruleBody }
	if code := e.do("GET", "/v1/rules?agent=codex", nil, &list); code != http.StatusOK || len(list.Rules) != 2 ||
		list.Rules[0].ID != r2.ID || !list.Rules[0].Active || list.Rules[1].Active || list.Rules[1].RevokedAt == nil {
		t.Fatalf("list: %d %+v", code, list)
	}
	if code := e.do("GET", "/v1/rules?agent=nobody", nil, &list); code != http.StatusOK || len(list.Rules) != 0 {
		t.Errorf("other agent: %d %+v", code, list)
	}
	if code := e.do("GET", "/v1/rules?agent=a%20b", nil, &eb); code != http.StatusBadRequest {
		t.Errorf("bad agent filter: %d", code)
	}

	var rv ruleBody
	if code := e.do("DELETE", "/v1/rules/"+r2.ID, nil, &rv); code != http.StatusOK || rv.Active || rv.RevokedAt == nil {
		t.Fatalf("revoke: %d %+v", code, rv)
	}
	if code := e.do("DELETE", "/v1/rules/"+r2.ID, nil, &eb); code != http.StatusConflict || eb.Error.Code != "invalid_state" {
		t.Errorf("revoke twice: %d %+v", code, eb)
	}
	if code := e.do("DELETE", "/v1/rules/NOPE", nil, &eb); code != http.StatusNotFound {
		t.Errorf("revoke unknown: %d", code)
	}
}

// In shared mode each user sees and changes only their own rules (D40).
func TestSharedRulesArePerUser(t *testing.T) {
	f := setupSharedAPI(t)
	ada, bo := f.signIn(t, "ada"), f.signIn(t, "bo")
	f.json(t, "POST", "/v1/agents", ada, `{"agent_id":"claude-code"}`, 201)
	body := `{"agent_id":"claude-code","kinds":["create"],"categories":["style"],"scopes":["agent"]}`
	if m := f.json(t, "POST", "/v1/rules", bo, body, 404); errCode(m) != "not_found" {
		t.Errorf("bo makes a rule for ada's agent: %v", m)
	}
	r := f.json(t, "POST", "/v1/rules", ada, body, 201)
	if r["owner_id"] != identity.UserOwnerID(f.idp.URL, "ada") {
		t.Errorf("owner = %v", r["owner_id"])
	}
	if rs := f.json(t, "GET", "/v1/rules", bo, "", 200)["rules"].([]any); len(rs) != 0 {
		t.Errorf("bo sees %v", rs)
	}
	f.json(t, "DELETE", "/v1/rules/"+r["id"].(string), bo, "", 404)
	if rs := f.json(t, "GET", "/v1/rules", ada, "", 200)["rules"].([]any); len(rs) != 1 || rs[0].(map[string]any)["active"] != true {
		t.Errorf("ada's rules = %v", rs)
	}
}
