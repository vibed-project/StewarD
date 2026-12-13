package proposals

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

// In shared mode a proposal lands under the key's owner, and only the
// user's own entries can be targets: org and team entries are not
// visible to proposals (ADR-0013).
func TestSharedProposals(t *testing.T) {
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	owner := identity.UserOwnerID("https://idp", "ada")
	if _, err := st.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: "ada", Name: "Ada", TeamID: "platform"}); err != nil {
		t.Fatal(err)
	}
	key, _, err := identity.IssueKey(ctx, st, owner, "claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceGrant(ctx, grants.Default(ulid.Make().String(), owner, "claude-code", time.Now())); err != nil {
		t.Fatal(err)
	}
	caller := identity.Caller{AgentID: "x", AgentFromKey: true, Key: key}
	mk := func(o string, s profile.Scope) profile.Entry {
		e, err := st.CreateEntry(ctx, o, profile.Entry{Scope: s, Category: profile.CategoryStyle, Key: "tone",
			Value: profile.Value{Text: "Terse."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	org, team, own := mk("org", profile.OrgScope()), mk("team:platform", profile.TeamScope()), mk(owner, profile.UserScope())
	svc := NewShared(st, nil)

	p, err := svc.Propose(ctx, caller, Input{Kind: store.ProposeCreate, Reason: "seen twice",
		Draft: draft(profile.UserScope(), profile.CategoryPreference, "lang", "German.")})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetProposal(ctx, owner, p.ID); err != nil || got.AgentID != "claude-code" {
		t.Errorf("stored under the user: %+v %v", got, err)
	}
	if _, err := svc.Propose(ctx, caller, Input{Kind: store.ProposeUpdate, TargetEntryID: own.ID, TargetVersion: 1, Reason: "r",
		Draft: draft(profile.UserScope(), profile.CategoryStyle, "tone", "Long.")}); err != nil {
		t.Errorf("update own entry: %v", err)
	}
	for name, target := range map[string]profile.Entry{"org": org, "team": team} {
		_, err := svc.Propose(ctx, caller, Input{Kind: store.ProposeUpdate, TargetEntryID: target.ID, TargetVersion: 1, Reason: "r",
			Draft: draft(target.Scope, profile.CategoryStyle, "tone", "Long.")})
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s entry as target: %v", name, err)
		}
	}
	if _, err := svc.Propose(ctx, caller, Input{Kind: store.ProposeCreate, Reason: "r",
		Draft: draft(profile.OrgScope(), profile.CategoryStyle, "x", "x")}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("create in org scope: %v", err)
	}
}
