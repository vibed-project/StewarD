package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store/postgres"
	"github.com/vibed-project/StewarD/internal/store/postgres/pgtest"
)

// serve in shared mode (make test-pg): plain with a warning, then encrypted
// with a key, then refused without it, with another one, and by a schema
// this binary does not know; each refusal says why.
func TestServeEncryption(t *testing.T) {
	dbURL := pgtest.Schema(t)
	t.Setenv("STEWARD_SMOKE_DB", dbURL)
	idp := oidcfake.New("steward", "s3cret")
	defer idp.Close()
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secret := write("oidc", "s3cret\n")
	const key1, key2 = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="
	k1, k2 := write("k1", key1+"\n"), write("k2", key2+"\n")

	// serve runs stewardd with the encryption setting until it is ready
	// (and stops it) or, with wantFail, until it exits by itself.
	serve := func(encryption string, wantFail bool) string {
		t.Helper()
		addr := freePort(t)
		cfg := write("steward.yaml", fmt.Sprintf(`mode: shared
listen: %q
public_url: http://%s
database: {url_env: STEWARD_SMOKE_DB}
oidc: {issuer: %s, client_id: steward, client_secret_file: %s}
%s
`, addr, addr, idp.URL, secret, encryption))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stderr := &syncBuffer{}
		done := make(chan int, 1)
		go func() { done <- run(ctx, []string{"serve", "--config", cfg}, io.Discard, stderr) }()
		if !wantFail {
			waitUp(t, "http://"+addr+"/readyz", stderr)
			cancel()
		}
		if code := <-done; (code != 0) != wantFail {
			t.Errorf("%q: exit %d: %s", encryption, code, stderr.String())
		}
		for _, s := range []string{key1, key2, "s3cret", dbURL} {
			if strings.Contains(stderr.String(), s) {
				t.Errorf("%q: a secret was printed: %s", encryption, stderr.String())
			}
		}
		return stderr.String()
	}
	want := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Errorf("output lacks %q: %s", p, out)
			}
		}
	}

	want(serve("", false), "level=WARN", "encryption at rest is off")
	st, err := postgres.Open(context.Background(), dbURL, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.CreateEntry(context.Background(), "user:ada", profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryContext,
		Value: profile.Value{Text: "canary"}, Sensitivity: profile.SensitivityNormal, Source: "user"}); err != nil {
		t.Fatal(err)
	}

	want(serve("encryption: {key_file: "+k1+"}", false), "encryption at rest is on", "encrypted stored profiles", "owners=1 rows=2")
	var plain int
	if err := st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM entries WHERE value LIKE '%canary%') + (SELECT COUNT(*) FROM entry_versions WHERE value LIKE '%canary%')`).Scan(&plain); err != nil || plain != 0 {
		t.Errorf("plain rows = %d, %v", plain, err)
	}
	want(serve("", true), "this database is encrypted; configure its master key")
	want(serve("encryption: {key_file: "+k2+"}", true), "master keys that are not configured")
	want(serve("encryption: {key_file: "+dir+"/none}", true), "encryption.key_file")
	want(serve("encryption: {key_file: "+k2+", additional_key_files: ["+k1+"]}", false), "data_keys_rewrapped=2")
	serve("encryption: {key_file: "+k2+"}", false)

	if _, err := st.DB().Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (999, now())`); err != nil {
		t.Fatal(err)
	}
	want(serve("encryption: {key_file: "+k2+"}", true), "upgraded by a newer stewardd")
}
