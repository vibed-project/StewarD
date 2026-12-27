//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

// masterKey writes a new master key file, as `openssl rand -base64 32`
// would, and returns its path.
func masterKey(t *testing.T, dir, name string) string {
	t.Helper()
	b := make([]byte, 32)
	rand.Read(b)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(base64.StdEncoding.EncodeToString(b)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// stored returns every row of the tables with content, as Postgres
// prints them, for looking for plain text.
func stored(t *testing.T, dbURL string) string {
	t.Helper()
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var b strings.Builder
	for _, table := range []string{"entries", "entry_versions", "proposals", "access_requests"} {
		rows, err := db.Query(`SELECT t::text FROM ` + table + ` t`)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			b.WriteString(table + " " + row + "\n")
		}
		rows.Close()
	}
	return b.String()
}

// TestM8Encryption runs the M8 done criteria against the binary on
// Postgres: a deployment with plain profiles turns encryption on, after
// which no content is readable in the database, agents and users see the
// same profiles, serve refuses to start without the key or with another,
// and the master key changes in three restarts.
func TestM8Encryption(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	u := newSharedSetup(t)
	ada := oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins"}}
	const (
		health   = "Recovering from knee surgery; no meetings before 10."
		orgRule  = "Never deploy on Fridays."
		draft    = "Prefers tables over bullet lists."
		why      = "seen in three reviews this week"
		askWhy   = "to plan around her appointments"
		later    = "Written after encryption was turned on."
		laterWhy = "asked for twice since"
		purposes = "plan the week"
	)
	secrets := []string{health, orgRule, draft, why, askWhy, later, laterWhy}
	checkStored := func(when string) {
		t.Helper()
		dump := stored(t, u.db)
		for _, s := range secrets {
			if strings.Contains(dump, s) {
				t.Errorf("%s: %q is readable in the database", when, s)
			}
		}
	}
	// Each phase signs in again and reads through a new agent session.
	read := func(s sharedServer, key string) view {
		t.Helper()
		cs := httpClient(t, ctx, s.base, key, "claude-code")
		defer cs.Close()
		return resolveVia(t, ctx, cs, purposes)
	}

	// 1. Plain: Ada writes, her agent suggests a change and asks for more.
	s := u.start(t, "")
	if !strings.Contains(s.logs.String(), "encryption at rest is off") {
		t.Errorf("no warning without a key: %s", s.logs.String())
	}
	session := s.signIn(t, ada)
	s.mustCreate(t, "/v1/entries", session, map[string]any{"scope": "user", "category": "context", "key": "health", "value": map[string]any{"text": health}})
	s.mustCreate(t, "/v1/org/entries", session, map[string]any{"scope": "org", "category": "boundary", "key": "deploys", "value": map[string]any{"text": orgRule}})
	var issued struct {
		Key string `json:"key"`
	}
	if code := s.call(t, "POST", "/v1/agents", session, map[string]any{"agent_id": "claude-code"}, &issued); code != 201 {
		t.Fatalf("key: %d", code)
	}
	cs := httpClient(t, ctx, s.base, issued.Key, "claude-code")
	args := createArgs("agent:claude-code", "style", "", draft)
	args["reason"] = why
	if p, errText := propose(t, ctx, cs, args); p == nil || p["status"] != "pending" {
		t.Fatalf("propose: %v %s", p, errText)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "request_access",
		Arguments: map[string]any{"categories": []string{"context"}, "reason": askWhy}})
	if err != nil || res.IsError {
		t.Fatalf("request_access: %v %+v", err, res)
	}
	cs.Close()
	if dump := stored(t, u.db); !strings.Contains(dump, health) || !strings.Contains(dump, askWhy) {
		t.Fatalf("the plain database does not hold the content; the check would prove nothing:\n%s", dump)
	}
	before := read(s, issued.Key)
	s.stop()

	// 2. With a key: the first start encrypts what is stored.
	keys := t.TempDir()
	k1 := masterKey(t, keys, "2026-12")
	k2 := masterKey(t, keys, "2027-06")
	s = u.start(t, "encryption:\n  key_file: "+k1+"\n")
	for _, want := range []string{"encryption at rest is on", "encrypted stored profiles", "rows=", "data_keys_rewrapped=0"} {
		if !strings.Contains(s.logs.String(), want) {
			t.Errorf("start with a key does not log %q: %s", want, s.logs.String())
		}
	}
	checkStored("after the first start with a key")
	if after := read(s, issued.Key); texts(after) != texts(before) || !has(after, health) || !has(after, orgRule) {
		t.Errorf("the agent's view changed:\nbefore %s\nafter  %s", texts(before), texts(after))
	}
	session = s.signIn(t, ada)
	var pending struct {
		Proposals []struct {
			Reason string `json:"reason"`
		}
	}
	if code := s.call(t, "GET", "/v1/proposals", session, nil, &pending); code != 200 || len(pending.Proposals) != 1 || pending.Proposals[0].Reason != why {
		t.Errorf("suggestions after encryption: %d %+v", code, pending.Proposals)
	}
	s.mustCreate(t, "/v1/entries", session, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": later}})
	cs = httpClient(t, ctx, s.base, issued.Key, "claude-code")
	args = createArgs("agent:claude-code", "style", "", "Answers in German.")
	args["reason"] = laterWhy
	if p, errText := propose(t, ctx, cs, args); p == nil || p["status"] != "pending" {
		t.Fatalf("propose with encryption on: %v %s", p, errText)
	}
	cs.Close()
	checkStored("after a write with encryption on")
	var verify struct {
		OK bool `json:"ok"`
	}
	if code := s.call(t, "GET", "/v1/ledger/verify", session, nil, &verify); code != 200 || !verify.OK {
		t.Errorf("ledger verify: %d %+v", code, verify)
	}
	s.stop()

	// 3. Without the key, or with another one, serve refuses to start.
	if out := u.refuse(t, ""); !strings.Contains(out, "this database is encrypted; configure its master key") {
		t.Errorf("start without the key: %s", out)
	}
	if out := u.refuse(t, "encryption:\n  key_file: "+k2+"\n"); !strings.Contains(out, "needs master keys that are not configured") {
		t.Errorf("start with another key: %s", out)
	}

	// 4. Change the master key: add, swap, remove.
	s = u.start(t, "encryption:\n  key_file: "+k1+"\n  additional_key_files: ["+k2+"]\n")
	s.stop()
	s = u.start(t, "encryption:\n  key_file: "+k2+"\n  additional_key_files: ["+k1+"]\n")
	if !strings.Contains(s.logs.String(), "data_keys_rewrapped=2") {
		t.Errorf("the swap does not move the data keys: %s", s.logs.String())
	}
	s.stop()
	if out := u.refuse(t, "encryption:\n  key_file: "+k1+"\n"); !strings.Contains(out, "needs master keys that are not configured") {
		t.Errorf("start with the old key after the change: %s", out)
	}
	s = u.start(t, "encryption:\n  key_file: "+k2+"\n")
	if v := read(s, issued.Key); !has(v, health) || !has(v, later) || !has(v, orgRule) {
		t.Errorf("after the key change: %s", texts(v))
	}
	checkStored("after the key change")
}
