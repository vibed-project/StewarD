package postgres

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/vibed-project/StewarD/internal/erase"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/seal"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/storetest"
)

func testKey(t *testing.T, fill byte) seal.MasterKey {
	t.Helper()
	k, err := seal.ParseMasterKey([]byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// testKeys is a keyring of keys made of the given bytes, the first being
// the primary.
func testKeys(t *testing.T, primary byte, additional ...byte) *seal.Keyring {
	t.Helper()
	var more []seal.MasterKey
	for _, b := range additional {
		more = append(more, testKey(t, b))
	}
	r, err := seal.NewKeyring(testKey(t, primary), more...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func entry(text string) profile.Entry {
	return profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryContext,
		Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal, Source: "user"}
}

func mustCreate(t *testing.T, s store.Tx, owner, text string) profile.Entry {
	t.Helper()
	e, err := s.CreateEntry(ctx, owner, entry(text))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// dump returns every row of every table as text, as a database dump has it.
func dump(t *testing.T, s *Store) string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := collect(rows, func(r scanner) (n string, err error) { return n, r.Scan(&n) })
	if err != nil || len(tables) < 10 {
		t.Fatalf("tables: %v %v", tables, err)
	}
	var b strings.Builder
	for _, table := range tables {
		rows, err := s.DB().Query(`SELECT r::text FROM ` + table + ` r`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := collect(rows, func(r scanner) (l string, err error) { return l, r.Scan(&l) })
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

// What people and agents write is not in the database; without a key all
// of it is, which shows that the dump would find it.
func TestNoContentInTheDatabase(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys *seal.Keyring
	}{{"encrypted", testKeys(t, 1)}, {"plain", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			s := openWith(t, emptySchema(t), Options{Keys: tc.keys})
			const owner = "user:ada"
			e := entry("canary-value-1")
			e.Category = profile.CategoryExpectation
			e.Schema = json.RawMessage(`{"json_schema":{"type":"object","description":"canary-schema"}}`)
			created, err := s.CreateEntry(ctx, owner, e)
			if err != nil {
				t.Fatal(err)
			}
			e.Value.Text = "canary-value-2"
			if _, err := s.UpdateEntry(ctx, owner, created.ID, 1, e); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DeleteEntry(ctx, owner, created.ID, 2); err != nil {
				t.Fatal(err)
			}
			imported := entry("canary-import")
			imported.ID, imported.Version, imported.CreatedAt, imported.UpdatedAt = "IMPORTED1", 1, s.now(), s.now()
			if err := s.ImportEntryVersions(ctx, owner, []profile.Entry{imported}); err != nil {
				t.Fatal(err)
			}
			k, err := s.CreateKey(ctx, owner, store.ClientKey{AgentID: "codex", KeyHash: hexOf("k"), Fingerprint: hexOf("f")[:16],
				Status: store.KeyApproved, Origin: store.KeyOriginIssued})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateRequest(ctx, owner, store.AccessRequest{AgentID: "codex", KeyID: k.ID,
				Categories: []profile.Category{profile.CategoryStyle}, Reason: "canary-request"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateProposal(ctx, owner, store.Proposal{AgentID: "codex", KeyID: k.ID, Kind: store.ProposeCreate, Reason: "canary-reason",
				Draft: &store.EntryDraft{Scope: profile.AgentScope("codex"), Category: profile.CategoryStyle,
					Value: profile.Value{Text: "canary-draft"}, Sensitivity: profile.SensitivityNormal}}); err != nil {
				t.Fatal(err)
			}
			d := dump(t, s)
			for _, c := range []string{"canary-value-1", "canary-value-2", "canary-schema", "canary-import",
				"canary-request", "canary-reason", "canary-draft"} {
				if found := strings.Contains(d, c); found != (tc.keys == nil) {
					t.Errorf("%s in the database: %v", c, found)
				}
			}
		})
	}
}

// spec/encryption.md, "Encryption on": which databases open with which keys.
func TestOpenChecksTheKeys(t *testing.T) {
	dbURL := emptySchema(t)
	tryOpen := func(keys *seal.Keyring) error {
		s, err := Open(ctx, dbURL, Options{Keys: keys})
		if err == nil {
			s.Close()
		}
		return err
	}
	if err := tryOpen(nil); err != nil {
		t.Fatalf("plain: %v", err)
	}
	s := openWith(t, dbURL, Options{Keys: testKeys(t, 1)}) // turns it on
	mustCreate(t, s, "user:ada", "x")
	k1, k2 := testKey(t, 1).ID(), testKey(t, 2).ID()

	if err := tryOpen(nil); !errors.Is(err, ErrEncryption) || !strings.Contains(err.Error(), "configure its master key") {
		t.Errorf("encrypted, no key: %v", err)
	}
	if err := tryOpen(testKeys(t, 2)); !errors.Is(err, ErrEncryption) || !strings.Contains(err.Error(), k1) || strings.Contains(err.Error(), k2) {
		t.Errorf("encrypted, another key: %v", err)
	}
	for name, keys := range map[string]*seal.Keyring{"same": testKeys(t, 1), "additional": testKeys(t, 2, 1)} {
		if err := tryOpen(keys); err != nil {
			t.Errorf("%s key: %v", name, err)
		}
	}
	// A key id that matches but a key that does not open org's data key.
	mustExec(t, s, `UPDATE owner_keys SET wrapped = (SELECT wrapped FROM owner_keys WHERE owner_id = 'user:ada') WHERE owner_id = 'org'`)
	if err := tryOpen(testKeys(t, 1)); !errors.Is(err, ErrEncryption) {
		t.Errorf("org's data key does not open: %v", err)
	}
}

// A process without a key that was already running when encryption was
// turned on neither reads encrypted rows nor writes plain ones.
func TestRunningWithoutAKeyFailsClosed(t *testing.T) {
	dbURL := emptySchema(t)
	old := openWith(t, dbURL, Options{})
	before := mustCreate(t, old, "user:ada", "before")
	s := openWith(t, dbURL, Options{Keys: testKeys(t, 1)})
	after := mustCreate(t, s, "user:ada", "after")

	if _, err := old.CreateEntry(ctx, "user:ada", entry("plain")); !errors.Is(err, ErrEncryption) {
		t.Errorf("create: %v", err)
	}
	if _, err := old.CreateEntry(ctx, "user:new", entry("plain")); !errors.Is(err, ErrEncryption) {
		t.Errorf("create for a new owner: %v", err)
	}
	if _, err := old.UpdateEntry(ctx, "user:ada", before.ID, 1, entry("plain")); !errors.Is(err, ErrEncryption) {
		t.Errorf("update a plain entry: %v", err)
	}
	if _, err := old.GetEntry(ctx, "user:ada", after.ID); !errors.Is(err, ErrEncryption) {
		t.Errorf("read: %v", err)
	}
	// The one with the key reads both, and an update encrypts.
	if es, err := s.ListEntries(ctx, "user:ada", store.ListOptions{}); err != nil || len(es) != 2 {
		t.Errorf("list: %v %v", es, err)
	}
	if _, err := s.UpdateEntry(ctx, "user:ada", before.ID, 1, entry("updated-canary")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dump(t, s), "updated-canary") {
		t.Error("the update was stored as plain text")
	}
}

// Content moved to another record or owner, or changed, is an error for
// every read that includes it; nothing is skipped and nothing is quoted.
func TestTamperedContentFailsTheRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		// %a and %b are Ada's entries, %c is Bo's.
		sql string
	}{
		{"swapped with another entry", `UPDATE entries SET value = (SELECT value FROM entries WHERE id = '%b') WHERE id = '%a'`},
		{"another owner's content and key", `UPDATE entries e SET value = o.value, enc_key = o.enc_key FROM entries o WHERE o.id = '%c' AND e.id = '%a'`},
		{"another owner's row", `UPDATE entries SET owner_id = 'user:ada' WHERE id = '%c'`},
		{"changed", `UPDATE entries SET value = 'AAAA' || substr(value, 5) WHERE id = '%a'`},
		{"plain text under a key", `UPDATE entries SET value = '{"text":"forged"}' WHERE id = '%a'`},
		{"added schema", `UPDATE entries SET schema = value WHERE id = '%a'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openWith(t, emptySchema(t), Options{Keys: testKeys(t, 1)})
			a, b := mustCreate(t, s, "user:ada", "secret a"), mustCreate(t, s, "user:ada", "secret b")
			c := mustCreate(t, s, "user:bo", "secret c")
			mustExec(t, s, strings.NewReplacer("%a", a.ID, "%b", b.ID, "%c", c.ID).Replace(tc.sql))
			es, err := s.ListEntries(ctx, "user:ada", store.ListOptions{})
			if !errors.Is(err, ErrEncryption) || es != nil {
				t.Fatalf("list = %v, %v", es, err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "forged") {
				t.Errorf("the error quotes content: %v", err)
			}
			if !strings.Contains(err.Error(), "entry "+a.ID) && !strings.Contains(err.Error(), "entry "+c.ID) {
				t.Errorf("the error does not name the record: %v", err)
			}
		})
	}
}

// A data key created in a savepoint that is rolled back is gone: the
// transaction must not go on sealing with it.
func TestDataKeyRolledBackWithSavepoint(t *testing.T) {
	s := openWith(t, emptySchema(t), Options{Keys: testKeys(t, 1)})
	err := s.InTx(ctx, func(tx store.Tx) error {
		boom := errors.New("boom")
		if err := tx.Savepoint(ctx, func(tx store.Tx) error {
			mustCreate(t, tx, "user:ada", "undone")
			return boom
		}); !errors.Is(err, boom) {
			t.Errorf("savepoint: %v", err)
		}
		_, err := tx.CreateEntry(ctx, "user:ada", entry("kept"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if es, err := s.ListEntries(ctx, "user:ada", store.ListOptions{}); err != nil || len(es) != 1 || es[0].Value.Text != "kept" {
		t.Errorf("entries = %v, %v", es, err)
	}
}

// Replicas that turn encryption on together, and first writes of one owner
// at the same time, agree on one data key.
func TestConcurrentDataKeyCreation(t *testing.T) {
	dbURL := emptySchema(t)
	openWith(t, dbURL, Options{})
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(ctx, dbURL, Options{Keys: testKeys(t, 1)})
			if err != nil {
				t.Errorf("open: %v", err)
				return
			}
			defer s.Close()
			if _, err := s.CreateEntry(ctx, "user:ada", entry("x")); err != nil {
				t.Errorf("create: %v", err)
			}
		}()
	}
	wg.Wait()
	s := openWith(t, dbURL, Options{Keys: testKeys(t, 1)})
	if es, err := s.ListEntries(ctx, "user:ada", store.ListOptions{}); err != nil || len(es) != 6 {
		t.Errorf("entries: %d, %v", len(es), err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM owner_keys`).Scan(&n); err != nil || n != 2 {
		t.Errorf("data keys = %d, %v; want one for org and one for ada", n, err)
	}
}

// Erasing an account deletes its data key and no one else's; the account
// can be used again with a new one.
func TestEraseDeletesTheDataKey(t *testing.T) {
	s := openWith(t, emptySchema(t), Options{Keys: testKeys(t, 1)})
	fillAccount(t, s, "user:ada", "ada")
	fillAccount(t, s, "user:cy", "cy")
	keyOf := func(owner string) (id string) {
		s.DB().QueryRow(`SELECT id FROM owner_keys WHERE owner_id = $1`, owner).Scan(&id)
		return id
	}
	first, cy := keyOf("user:ada"), keyOf("user:cy")
	if first == "" || cy == "" {
		t.Fatal("no data keys")
	}
	if err := erase.EraseAccount(ctx, s, erase.Account{OwnerID: "user:ada", By: "user:ada"}); err != nil {
		t.Fatal(err)
	}
	if keyOf("user:ada") != "" || keyOf("user:cy") != cy || len(rowsOf(t, s, "user:ada")) != 0 {
		t.Errorf("after the erase: ada %q, cy %q, ada's rows %v", keyOf("user:ada"), keyOf("user:cy"), rowsOf(t, s, "user:ada"))
	}
	mustCreate(t, s, "user:ada", "again")
	if k := keyOf("user:ada"); k == "" || k == first {
		t.Errorf("new data key = %q, first %q", k, first)
	}
}

// Turning encryption on for a database with content encrypts every row;
// everything reads as before and the ledger still verifies.
func TestEncryptStored(t *testing.T) {
	dbURL := emptySchema(t)
	clock := storetest.NewClock()
	plain := openWith(t, dbURL, Options{Now: clock.Now})
	fillAccount(t, plain, "user:ada", "ada-canary")
	fillAccount(t, plain, "user:bo", "bo-canary")
	org := entry("org-canary")
	org.Scope = profile.OrgScope()
	if _, err := plain.CreateEntry(ctx, "org", org); err != nil {
		t.Fatal(err)
	}
	// One more than a batch, so the pass has to take several.
	for i := range encryptBatch + 1 {
		mustCreate(t, plain, "user:many", fmt.Sprintf("many-canary %d", i))
	}
	owners := []string{"user:ada", "user:bo", "org", "user:many"}
	read := func(s *Store) string {
		t.Helper()
		var all []any
		for _, o := range owners {
			es, err1 := s.ListEntries(ctx, o, store.ListOptions{IncludeDeleted: true})
			vs, err2 := s.ListEntryVersions(ctx, o)
			ps, err3 := s.ListProposals(ctx, o, store.ProposalFilter{})
			rs, err4 := s.ListRequests(ctx, o, "")
			if err := errors.Join(err1, err2, err3, err4); err != nil {
				t.Fatal(err)
			}
			all = append(all, es, vs, ps, rs)
		}
		b, err := json.Marshal(all)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := read(plain)
	if n, err := plain.EncryptStored(ctx, nil); err != nil || n != (EncryptResult{}) {
		t.Errorf("without a key: %+v, %v", n, err)
	}

	s := openWith(t, dbURL, Options{Now: clock.Now, Keys: testKeys(t, 1)})
	n, err := s.EncryptStored(ctx, nil)
	// ada and bo: entry, 2 versions, proposal, request; org: 1+1.
	if want := (EncryptResult{Owners: 4, Rows: 5 + 5 + 2 + 2*(encryptBatch+1)}); err != nil || n != want {
		t.Errorf("pass = %+v, %v; want %+v", n, err, want)
	}
	if after := read(s); after != before {
		t.Error("the content reads differently after the pass")
	}
	// Names, agent ids and ledger purposes stay plain, so look at the
	// content tables only.
	for _, e := range encryptedTables {
		for _, c := range e.columns {
			if c == "" {
				continue
			}
			var left int
			if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ` + e.table + ` WHERE enc_key IS NULL OR ` + c + ` LIKE '%canary%'`).Scan(&left); err != nil || left != 0 {
				t.Errorf("%s.%s: %d plain rows, %v", e.table, c, left, err)
			}
		}
	}
	if r := verifyStored(t, s, "user:ada"); !r.OK || r.Count != 2 {
		t.Errorf("ada's chain = %+v", r)
	}
	if n, err := s.EncryptStored(ctx, nil); err != nil || n != (EncryptResult{}) {
		t.Errorf("second pass = %+v, %v; want nothing to do", n, err)
	}
}

// Replicas may make the pass together while one of them serves writes.
func TestEncryptStoredConcurrently(t *testing.T) {
	dbURL := emptySchema(t)
	plain := openWith(t, dbURL, Options{})
	for i := range 60 {
		mustCreate(t, plain, fmt.Sprintf("user:%d", i%6), "canary")
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(ctx, dbURL, Options{Keys: testKeys(t, 1)})
			if err != nil {
				t.Errorf("open: %v", err)
				return
			}
			defer s.Close()
			if _, err := s.EncryptStored(ctx, nil); err != nil {
				t.Errorf("pass: %v", err)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The old process: each write lands before the pass reaches its
			// owner, or is refused. Never plain behind it.
			for i := range 6 {
				if _, err := plain.CreateEntry(ctx, fmt.Sprintf("user:%d", i), entry("canary")); err != nil && !errors.Is(err, ErrEncryption) {
					t.Errorf("plain write: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	s := openWith(t, dbURL, Options{Keys: testKeys(t, 1)})
	if strings.Contains(dump(t, s), "canary") {
		t.Error("plain text left after the passes")
	}
	for i := range 6 {
		if _, err := s.ListEntryVersions(ctx, fmt.Sprintf("user:%d", i)); err != nil {
			t.Error(err)
		}
	}
}

// spec/encryption.md, "Changing the master key": at every step, replicas
// of this step and of the one before read what the other writes.
func TestChangeTheMasterKey(t *testing.T) {
	dbURL := emptySchema(t)
	steps := []*seal.Keyring{testKeys(t, 1), testKeys(t, 1, 2), testKeys(t, 2, 1), testKeys(t, 2)}
	var old *Store
	count := 0
	for i, keys := range steps {
		s := openWith(t, dbURL, Options{Keys: keys})
		if _, err := s.EncryptStored(ctx, nil); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		for _, w := range []*Store{old, s} {
			if w == nil {
				continue
			}
			mustCreate(t, w, "user:ada", "x")
			mustCreate(t, w, fmt.Sprintf("user:new-%d-%d", i, count), "x") // a new data key
			count++
		}
		for _, r := range []*Store{old, s} {
			if r == nil {
				continue
			}
			if es, err := r.ListEntries(ctx, "user:ada", store.ListOptions{}); err != nil || len(es) != count {
				t.Errorf("step %d: %d entries, %v; want %d", i, len(es), err, count)
			}
		}
		// What housekeeping does once only this step's replicas are left.
		if _, err := s.EncryptStored(ctx, nil); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		old = s
	}
	// The old key alone no longer opens it.
	if _, err := Open(ctx, dbURL, Options{Keys: testKeys(t, 1)}); !errors.Is(err, ErrEncryption) || !strings.Contains(err.Error(), testKey(t, 2).ID()) {
		t.Errorf("with the replaced key: %v", err)
	}
}
