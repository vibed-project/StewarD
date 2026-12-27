package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/authz"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// fakeDecider denies the resource ids in deny (with their reasons), or
// fails with err; it records every request.
type fakeDecider struct {
	mu    sync.Mutex
	deny  map[string]string
	err   error
	short bool // answers one decision too few
	asked [][]authz.Request
}

func (f *fakeDecider) Evaluate(_ context.Context, reqs []authz.Request) ([]authz.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, reqs)
	if f.err != nil {
		return nil, f.err
	}
	out := []authz.Decision{}
	for _, r := range reqs {
		reason, denied := f.deny[r.Resource.ID]
		out = append(out, authz.Decision{Allow: !denied, Reason: reason})
	}
	if f.short {
		out = out[:len(out)-1]
	}
	return out, nil
}

func (f *fakeDecider) resources() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, b := range f.asked {
		for _, r := range b {
			out = append(out, r.Resource.ID)
		}
	}
	slices.Sort(out)
	return out
}

type policyFixture struct {
	sharedFixture
	pdp                         *fakeDecider
	owner                       string
	caller                      identity.Caller
	org, tone, health, ownLimit profile.Entry
}

func setupPolicy(t *testing.T) policyFixture {
	t.Helper()
	f := setupShared(t)
	owner, caller := f.user(t, "ada", "")
	p := policyFixture{sharedFixture: f, pdp: &fakeDecider{}, owner: owner, caller: caller}
	p.org = f.add(t, profile.OwnerOrg, profile.OrgScope(), profile.CategoryBoundary, "deploys", "Never deploy on Fridays.")
	p.tone = f.add(t, owner, profile.UserScope(), profile.CategoryStyle, "tone", "Answer tersely.")
	p.health = f.add(t, owner, profile.UserScope(), profile.CategoryContext, "health", "Knee surgery; no meetings before 10.")
	p.ownLimit = f.add(t, owner, profile.UserScope(), profile.CategoryBoundary, "", "Ask before deleting files.")
	f.svc.Policy = p.pdp
	return p
}

func entryIDs(rs []ledger.EntryRef) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// Without a policy decision point nothing is asked and nothing changes:
// the view and the ledger event carry no withheld field at all.
func TestNoPolicyIsTodaysResolve(t *testing.T) {
	p := setupPolicy(t)
	p.svc.Policy = nil
	v := p.resolve(t, p.caller)
	if v.Access.Decision != ledger.DecisionDelivered || len(v.Entries) != 4 || v.Withheld != nil {
		t.Fatalf("view: %+v", v)
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "withheld") {
		t.Errorf("the view mentions withheld: %s", b)
	}
	evs := p.ledger(t, p.owner)
	if b, _ := json.Marshal(evs[0]); strings.Contains(string(b), "withheld") || evs[0].Withheld != nil {
		t.Errorf("the event mentions withheld: %s", b)
	}
	if len(p.pdp.asked) != 0 {
		t.Errorf("asked %v", p.pdp.asked)
	}
}

// The PDP is asked once per category and scope among what the grant
// allows, withholds a group, and the ledger records it with the reason.
func TestPolicyWithholdsAGroup(t *testing.T) {
	p := setupPolicy(t)
	p.pdp.deny = map[string]string{"context@user": "Health data stays with HR."}
	v := p.resolve(t, p.caller)
	if v.Access.Decision != ledger.DecisionDelivered || !strings.Contains(v.Access.Message, "withheld") {
		t.Errorf("access: %+v", v.Access)
	}
	if got, want := ids(v), sorted(p.org, p.tone, p.ownLimit); !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	if len(v.Withheld) != 1 || v.Withheld[0] != (Withheld{Category: profile.CategoryContext, Scope: "user"}) {
		t.Errorf("view withheld: %+v", v.Withheld)
	}
	if got := p.pdp.resources(); !slices.Equal(got, []string{"boundary@org", "boundary@user", "context@user", "style@user"}) {
		t.Errorf("asked about %v", got)
	}
	ev := p.ledger(t, p.owner)[0]
	if ev.Decision != ledger.DecisionDelivered || ev.GrantID == nil || len(ev.Entries) != 3 {
		t.Errorf("event: %+v", ev)
	}
	if len(ev.Withheld) != 1 || ev.Withheld[0].Reason != "Health data stays with HR." ||
		!slices.Equal(entryIDs(ev.Withheld[0].Entries), []string{p.health.ID}) || ev.Withheld[0].Entries[0].Version != 1 {
		t.Errorf("event withheld: %+v", ev.Withheld)
	}
}

// The PDP only narrows: it is never asked about what the grant does not
// allow, and allowing everything delivers exactly the grant's view.
func TestPolicyCannotWiden(t *testing.T) {
	p := setupPolicy(t)
	g, err := grants.New(grants.Input{Categories: []string{"style"}},
		ulid.Make().String(), p.owner, "claude-code", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.st.ReplaceGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	v := p.resolve(t, p.caller)
	if got, want := ids(v), sorted(p.org, p.tone, p.ownLimit); !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v", got, want)
	}
	if got := p.pdp.resources(); slices.Contains(got, "context@user") {
		t.Errorf("asked about an entry the grant does not allow: %v", got)
	}
}

// A denied boundary, a failing or a short answer: nothing is delivered,
// the read is denied and every group is recorded as withheld.
func TestPolicyFailsClosed(t *testing.T) {
	for name, set := range map[string]func(*fakeDecider){
		"boundary denied": func(d *fakeDecider) { d.deny = map[string]string{"boundary@org": "No."} },
		"unavailable":     func(d *fakeDecider) { d.err = authz.ErrUnavailable },
		"other error":     func(d *fakeDecider) { d.err = errors.New("boom") },
		"short answer":    func(d *fakeDecider) { d.short = true },
	} {
		t.Run(name, func(t *testing.T) {
			p := setupPolicy(t)
			set(p.pdp)
			v := p.resolve(t, p.caller)
			if v.Access.Decision != ledger.DecisionDenied || v.Access.GrantID != "" || len(v.Entries) != 0 || len(v.Withheld) != 4 {
				t.Errorf("view: %+v", v)
			}
			ev := p.ledger(t, p.owner)[0]
			if ev.Decision != ledger.DecisionDenied || ev.GrantID != nil || len(ev.Entries) != 0 || len(ev.Withheld) != 4 {
				t.Fatalf("event: %+v", ev)
			}
			var all []ledger.EntryRef
			for _, w := range ev.Withheld {
				all = append(all, w.Entries...)
				if w.Reason == "" {
					t.Errorf("no reason: %+v", w)
				}
			}
			if got, want := entryIDs(all), sorted(p.org, p.tone, p.health, p.ownLimit); !slices.Equal(got, want) {
				t.Errorf("withheld %v, want %v", got, want)
			}
		})
	}
}

// Only a delivery asks: an unknown, pending or ungranted key, or an
// empty profile, makes no call.
func TestPolicyAskedOnlyForDeliveries(t *testing.T) {
	p := setupPolicy(t)
	unknown := p.caller
	unknown.Key = "stwd_" + strings.Repeat("a", 52)
	if v := p.resolve(t, unknown); v.Access.Decision != ledger.DecisionDenied {
		t.Fatalf("unknown key: %+v", v.Access)
	}
	g, err := p.st.CurrentGrant(ctx, p.owner, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.st.RevokeGrant(ctx, p.owner, g.ID); err != nil {
		t.Fatal(err)
	}
	if v := p.resolve(t, p.caller); v.Access.Decision != ledger.DecisionDenied {
		t.Fatalf("no grant: %+v", v.Access)
	}
	_, c := p.user(t, "bo", "")
	if v := p.resolve(t, c); v.Access.Decision != ledger.DecisionDelivered || len(v.Entries) != 1 {
		t.Fatalf("bo: %+v", v) // only the org boundary
	}
	if got := p.pdp.resources(); !slices.Equal(got, []string{"boundary@org"}) {
		t.Errorf("asked about %v", got)
	}
}

// The subject names only verified facts: no purpose, no reported client.
func TestPolicyRequestShape(t *testing.T) {
	p := setupPolicy(t)
	c := p.caller
	c.Client = "chosen-by-the-caller"
	if _, err := p.svc.Resolve(ctx, c, "a purpose the caller chose"); err != nil {
		t.Fatal(err)
	}
	r := p.pdp.asked[0][0]
	b, _ := json.Marshal(r)
	for _, bad := range []string{"chosen-by-the-caller", "a purpose the caller chose"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the request carries %q: %s", bad, b)
		}
	}
	user, _ := r.Subject.Properties["user"].(map[string]any)
	if r.Subject.Type != "agent" || r.Subject.ID != "claude-code" || r.Action.Name != "read" || r.Resource.Type != "steward_entries" ||
		r.Subject.Properties["owner_id"] != p.owner || user["iss"] != "https://idp" || user["sub"] != "ada" ||
		r.Subject.Properties["key_fingerprint"] == nil || r.Subject.Properties["spiffe_id"] != nil {
		t.Errorf("request: %s", b)
	}
}

// Over the SPIFFE listener the subject also names the verified peer.
func TestPolicySubjectNamesTheSPIFFEPeer(t *testing.T) {
	p := setupPolicy(t)
	const keeper = "spiffe://example.org/hived/acme/keeper"
	d := decision{owner: p.owner, agentID: "claude-code", caller: identity.Caller{Peer: keeper, SessionID: "run-7"},
		key: &store.ClientKey{Fingerprint: "f", Hived: &store.HivedAgent{Hive: "acme", Colony: "c", Agent: "claude-code"}}}
	err := p.st.InTx(ctx, func(tx store.Tx) error {
		sub, err := p.svc.policySubject(ctx, tx, d)
		if err != nil {
			return err
		}
		hv, _ := sub.Properties["hived"].(map[string]any)
		if sub.Properties["spiffe_id"] != keeper || hv["run"] != "run-7" || hv["hive"] != "acme" {
			t.Errorf("subject: %+v", sub)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
