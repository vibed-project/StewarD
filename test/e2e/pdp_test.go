//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

// authzen is a fake policy decision point speaking the AuthZEN batch
// evaluation API: it denies the resource ids in deny, or answers too
// late when slow is set.
type authzen struct {
	mu     sync.Mutex
	deny   map[string]string
	slow   bool
	calls  int
	bearer string
	asked  []map[string]any
}

func (a *authzen) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.calls++
	a.bearer = r.Header.Get("Authorization")
	slow := a.slow
	a.mu.Unlock()
	if r.URL.Path != "/access/v1/evaluations" {
		http.NotFound(w, r)
		return
	}
	if slow {
		time.Sleep(time.Second)
	}
	var body struct {
		Evaluations []map[string]any `json:"evaluations"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []map[string]any{}
	for _, e := range body.Evaluations {
		a.asked = append(a.asked, e)
		id, _ := e["resource"].(map[string]any)["id"].(string)
		if reason, ok := a.deny[id]; ok {
			out = append(out, map[string]any{"decision": false, "context": map[string]any{"reason_user": map[string]any{"en": reason}}})
		} else {
			out = append(out, map[string]any{"decision": true})
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"evaluations": out})
}

type withheldView struct {
	view
	Withheld []struct {
		Category string `json:"category"`
		Scope    string `json:"scope"`
	} `json:"withheld"`
}

type withheldEvent struct {
	event
	Withheld []struct {
		Category string `json:"category"`
		Scope    string `json:"scope"`
		Reason   string `json:"reason"`
		Entries  []struct {
			ID string `json:"id"`
		} `json:"entries"`
	} `json:"withheld"`
}

func resolveWithheld(t *testing.T, ctx context.Context, cs *mcp.ClientSession, purpose string) withheldView {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": purpose}})
	if err != nil || res.IsError {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var v withheldView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestPDPShared runs issue #27's done criteria against the binary on
// Postgres: a PDP withholds a category from a granted agent, the ledger
// records it with the PDP's reason, and an unreachable PDP returns nothing.
func TestPDPShared(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pdp := &authzen{deny: map[string]string{}}
	srv := httptest.NewServer(pdp)
	defer srv.Close()
	u := newSharedSetup(t)
	tok := filepath.Join(u.dir, "pdp-token")
	if err := os.WriteFile(tok, []byte("pdp-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := u.start(t, "pdp:\n  url: "+srv.URL+"\n  timeout: 300ms\n  token_file: "+tok+"\n")
	if !strings.Contains(s.logs.String(), "policy decision point is on") {
		t.Errorf("no start-up line: %s", s.logs.String())
	}
	const (
		orgRule = "Never deploy on Fridays."
		tone    = "Answer tersely."
		health  = "Knee surgery; no meetings before 10."
		why     = "Health data stays with HR."
	)
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins"}})
	s.mustCreate(t, "/v1/org/entries", ada, map[string]any{"scope": "org", "category": "boundary", "key": "deploys", "value": map[string]any{"text": orgRule}})
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": tone}})
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "context", "key": "health", "value": map[string]any{"text": health}})
	var issued struct {
		Key string `json:"key"`
	}
	if code := s.call(t, "POST", "/v1/agents", ada, map[string]any{"agent_id": "claude-code"}, &issued); code != 201 {
		t.Fatalf("key: %d", code)
	}
	agent := httpClient(t, ctx, s.base, issued.Key, "claude-code")
	ledger := func() []withheldEvent {
		t.Helper()
		var out struct{ Events []withheldEvent }
		if code := s.call(t, "GET", "/v1/ledger", ada, nil, &out); code != 200 {
			t.Fatalf("ledger: %d", code)
		}
		return out.Events
	}
	newest := func() withheldEvent {
		t.Helper()
		evs := ledger()
		last := evs[0]
		for _, e := range evs {
			if e.Seq > last.Seq {
				last = e
			}
		}
		return last
	}

	// 1. The PDP allows everything: the agent gets what the grant allows.
	if v := resolveWithheld(t, ctx, agent, "all allowed"); v.Access.Decision != "delivered" || len(v.Entries) != 3 || v.Withheld != nil {
		t.Errorf("all allowed: %s %+v", texts(v.view), v.Withheld)
	}
	if pdp.bearer != "Bearer pdp-secret" {
		t.Errorf("the PDP got Authorization %q", pdp.bearer)
	}

	// 2. It withholds context: the rest is delivered, the read records why.
	pdp.mu.Lock()
	pdp.deny["context@user"] = why
	pdp.mu.Unlock()
	v := resolveWithheld(t, ctx, agent, "plan the week")
	if v.Access.Decision != "delivered" || !has(v.view, orgRule) || !has(v.view, tone) || has(v.view, health) ||
		len(v.Withheld) != 1 || v.Withheld[0].Category != "context" || v.Withheld[0].Scope != "user" {
		t.Errorf("withheld: %s %+v %+v", texts(v.view), v.Withheld, v.Access)
	}
	if e := newest(); e.Decision != "delivered" || len(e.Entries) != 2 || len(e.Withheld) != 1 ||
		e.Withheld[0].Reason != why || len(e.Withheld[0].Entries) != 1 {
		t.Errorf("ledger: %+v", e)
	}

	// 3. It answers too late: nothing is delivered and the read is denied.
	pdp.mu.Lock()
	pdp.slow = true
	pdp.mu.Unlock()
	v = resolveWithheld(t, ctx, agent, "pdp down")
	if v.Access.Decision != "denied" || len(v.Entries) != 0 || len(v.Withheld) != 3 {
		t.Errorf("pdp down: %s %+v %+v", texts(v.view), v.Withheld, v.Access)
	}
	if e := newest(); e.Decision != "denied" || len(e.Entries) != 0 || len(e.Withheld) != 3 ||
		!strings.Contains(e.Withheld[0].Reason, "did not answer") {
		t.Errorf("ledger when down: %+v", e)
	}
	if !strings.Contains(s.logs.String(), "policy decision point: nothing delivered") {
		t.Errorf("no warning in the log: %s", s.logs.String())
	}

	// 4. Unreachable altogether.
	srv.Close()
	if v = resolveWithheld(t, ctx, agent, "pdp gone"); v.Access.Decision != "denied" || len(v.Entries) != 0 {
		t.Errorf("pdp gone: %s %+v", texts(v.view), v.Access)
	}

	// The ledger still verifies, withheld groups included.
	var verify struct {
		OK    bool `json:"ok"`
		Count int  `json:"count"`
	}
	if code := s.call(t, "GET", "/v1/ledger/verify", ada, nil, &verify); code != 200 || !verify.OK || verify.Count != 4 {
		t.Errorf("verify: %d %+v", code, verify)
	}
	// The PDP was never told what the caller chose.
	pdp.mu.Lock()
	defer pdp.mu.Unlock()
	b, _ := json.Marshal(pdp.asked)
	for _, bad := range []string{"plan the week", "all allowed"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the PDP was sent %q", bad)
		}
	}
}
