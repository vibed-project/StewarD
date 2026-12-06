// Command stewardd is the StewarD server: a user-owned profile, consent and
// access-ledger layer for AI agents.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/api"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/mcpserver"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
	"github.com/vibed-project/StewarD/internal/version"
	"github.com/vibed-project/StewarD/internal/webui"
)

// ownerID is the single implicit owner in local mode (ADR-0005).
const ownerID = "local"

const usage = `stewardd — user-owned profile and consent layer for AI agents

Usage:
  stewardd serve  [--db PATH] [--addr 127.0.0.1:7474]
      Web UI, REST API (/v1) and MCP over streamable HTTP (/mcp) on loopback.
  stewardd mcp    --agent ID [--workspace ID] [--key-file PATH] [--db PATH]
      MCP over stdio for one client. The first run creates the client's key
      and registers it as pending; the user approves it once.
  stewardd ui     [--db PATH] [--addr 127.0.0.1:7474] [--open]
      Print the link that logs you in to the web UI.
  stewardd agents list | approve AGENT | add AGENT | revoke AGENT [--key FP]
      See and decide which agents may read your profile. approve and add
      ask you to confirm at a terminal.
  stewardd ledger verify [--db PATH] [--head-seq N --head-hash HEX] [--json]
      Recompute the ledger hash chain. Exit status 1 if it is broken.
  stewardd version

The default database is %s.
`

// exit codes
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	printUsage := func(w io.Writer) { fmt.Fprintf(w, usage, defaultDBPath()) }
	if len(args) == 0 {
		printUsage(stderr)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "stewardd %s (commit %s, built %s)\n", version.Version, version.Commit, version.BuildDate)
		return exitOK
	case "help", "-h", "--help":
		printUsage(stdout)
		return exitOK
	case "serve":
		err = cmdServe(ctx, args[1:], stderr)
	case "mcp":
		err = cmdMCP(ctx, args[1:], stderr)
	case "ui":
		err = cmdUI(args[1:], stdout, stderr)
	case "agents":
		err = cmdAgents(ctx, args[1:], stdout, stderr)
	case "ledger":
		if len(args) < 2 || args[1] != "verify" {
			err = usageError{"usage: stewardd ledger verify [flags]"}
		} else {
			var broken bool
			broken, err = cmdLedgerVerify(ctx, args[2:], stdout, stderr)
			if err == nil && broken {
				return exitFailure
			}
		}
	default:
		fmt.Fprintf(stderr, "stewardd: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return exitUsage
	}
	var ue usageError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.As(err, &ue):
		fmt.Fprintf(stderr, "stewardd: %s\n", ue.msg)
		return exitUsage
	default:
		fmt.Fprintf(stderr, "stewardd: %v\n", err)
		return exitFailure
	}
}

func newFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("stewardd "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", defaultDBPath(), "database file")
	return fs, db
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Sprintf("unexpected argument %q", fs.Arg(0))}
	}
	return nil
}

// ---- serve

func cmdServe(ctx context.Context, args []string, stderr io.Writer) error {
	fs, dbPath := newFlags("serve", stderr)
	addr := fs.String("addr", "127.0.0.1:7474", "listen address; must be loopback in local mode")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := requireLoopback(*addr); err != nil {
		return usageError{err.Error()}
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))

	st, err := openStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	tokenPath := adminTokenPath(*dbPath)
	token, _, err := identity.LoadOrCreateSecret(tokenPath, identity.AdminTokenPrefix, identity.MintAdminToken)
	if err != nil {
		return err
	}
	apiHandler, err := api.New(st, ownerID, token)
	if err != nil {
		return err
	}
	mcpSrv, err := mcpserver.New(resolve.New(st, ownerID), proposals.New(st, ownerID), mcpserver.HTTPCaller())
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", apiHandler)
	mux.Handle("/mcp", mcpserver.HTTPHandler(mcpSrv))
	mux.Handle("/", webui.Handler())

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: api.Guard(mux), ReadHeaderTimeout: 10 * time.Second}
	url := "http://" + ln.Addr().String()
	log.Info("stewardd serving", "url", url, "mcp", url+"/mcp", "db", *dbPath, "admin_token", tokenPath, "version", version.Version)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("stewardd shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Long-lived MCP streams may not finish in time; close them.
		_ = srv.Close()
	}
	return nil
}

// requireLoopback refuses to serve the unauthenticated M1 API beyond this
// machine.
func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--addr %q: %v", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--addr %q is not a loopback address; local mode has no authentication, so it only listens on 127.0.0.1, ::1 or localhost", addr)
}

// ---- mcp (stdio)

func cmdMCP(ctx context.Context, args []string, stderr io.Writer) error {
	fs, dbPath := newFlags("mcp", stderr)
	agent := fs.String("agent", "", "agent id for this client (required, self-reported)")
	workspace := fs.String("workspace", "", "workspace id (optional)")
	keyFile := fs.String("key-file", "", "client key file (default: <config dir>/steward/keys/<agent>.key)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *agent == "" {
		return usageError{"--agent is required, e.g. stewardd mcp --agent claude-code"}
	}
	if !profile.ValidID(*agent) {
		return usageError{fmt.Sprintf("--agent %q: use letters, digits and . _ : - (at most 128)", *agent)}
	}
	path := *keyFile
	if path == "" {
		var err error
		if path, err = identity.DefaultKeyPath(*agent); err != nil {
			return err
		}
	}
	st, err := openStore(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	key, err := stdioKey(ctx, st, *agent, path, stderr)
	if err != nil {
		return err
	}
	srv, err := mcpserver.New(resolve.New(st, ownerID), proposals.New(st, ownerID), mcpserver.StdioCaller(*agent, *workspace, key))
	if err != nil {
		return err
	}
	// stdout carries the protocol; nothing else may write to it.
	err = srv.Run(ctx, &mcp.StdioTransport{})
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, io.EOF)) {
		return nil
	}
	return err
}

// stdioKey loads or creates the key file and registers the key as pending
// if it is new (ADR-0006). It reports the key's state on stderr; stdout
// carries the protocol.
func stdioKey(ctx context.Context, st *sqlite.Store, agent, path string, stderr io.Writer) (string, error) {
	key, created, err := identity.LoadOrCreateKeyFile(path)
	if err != nil {
		return "", err
	}
	k, registered, err := identity.RegisterStdioKey(ctx, st, ownerID, agent, key, "")
	if err != nil {
		return "", err
	}
	fp := identity.FormatFingerprint(k.Fingerprint)
	switch {
	case k.AgentID != agent:
		fmt.Fprintf(stderr, "stewardd: the key in %s belongs to agent %q, not %q; StewarD will share nothing. Use another --key-file.\n", path, k.AgentID, agent)
	case k.Status == store.KeyRevoked:
		fmt.Fprintf(stderr, "stewardd: key %s for agent %q was revoked; StewarD will share nothing. Delete %s and restart to ask for approval again.\n", fp, agent, path)
	case k.Status == store.KeyPending:
		how := "is waiting"
		if registered {
			how = "is new and waits"
		}
		if created {
			how = "was created in " + path + " and waits"
		}
		fmt.Fprintf(stderr, "stewardd: key %s for agent %q %s for approval. Run `stewardd ui` and approve this fingerprint.\n", fp, agent, how)
	default:
		fmt.Fprintf(stderr, "stewardd: key %s for agent %q is approved.\n", fp, agent)
	}
	return key, nil
}

// ---- ledger verify

func cmdLedgerVerify(ctx context.Context, args []string, stdout, stderr io.Writer) (broken bool, err error) {
	fs, dbPath := newFlags("ledger verify", stderr)
	headSeq := fs.Int64("head-seq", 0, "seq of a previously recorded head (with --head-hash)")
	headHash := fs.String("head-hash", "", "hash of a previously recorded head (with --head-seq)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := parse(fs, args); err != nil {
		return false, err
	}
	var expected *ledger.Head
	if *headSeq != 0 || *headHash != "" {
		if *headSeq < 1 || len(*headHash) != 64 {
			return false, usageError{"--head-seq (>= 1) and --head-hash (64 hex characters) must be given together"}
		}
		expected = &ledger.Head{Seq: *headSeq, Hash: strings.ToLower(*headHash)}
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return false, fmt.Errorf("database %s: %w", *dbPath, err)
	}
	st, err := sqlite.Open(ctx, *dbPath, sqlite.Options{})
	if err != nil {
		return false, err
	}
	defer st.Close()
	evs, err := st.ListEvents(ctx, ownerID, store.LedgerFilter{})
	if err != nil {
		return false, err
	}
	r := ledger.Verify(evs, expected)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
		return !r.OK, nil
	}
	switch {
	case !r.OK:
		fmt.Fprintf(stdout, "BROKEN at seq %d: %s\n%d records verified before the break.\n", r.Broken, r.Reason, r.Count)
	case r.Head == nil:
		fmt.Fprintln(stdout, "OK: the ledger is empty.")
	default:
		fmt.Fprintf(stdout, "OK: %d records verified.\nhead seq %d\nhead hash %s\n", r.Count, r.Head.Seq, r.Head.Hash)
		fmt.Fprintln(stdout, "Keep the head somewhere else; passing it back with --head-seq/--head-hash detects removal of newer records.")
	}
	return !r.OK, nil
}

// ---- database location

// defaultDBPath follows ADR-0005: $XDG_DATA_HOME/steward/steward.db, or the
// platform's per-user data directory.
func defaultDBPath() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "steward", "steward.db")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "steward.db"
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "steward", "steward.db")
	}
	return filepath.Join(home, ".local", "share", "steward", "steward.db")
}

// adminTokenPath is where serve keeps the admin token: next to the
// database (ADR-0008).
func adminTokenPath(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), "admin.token") }

// openStore creates the directory (0700) and the database file (0600) if
// needed, then opens it. SQLite gives its -wal and -shm files the database
// file's permissions.
func openStore(ctx context.Context, path string) (*sqlite.Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case err == nil:
		f.Close()
	case errors.Is(err, os.ErrExist):
	default:
		return nil, fmt.Errorf("create %s: %w", path, err)
	}
	return sqlite.Open(ctx, path, sqlite.Options{})
}
