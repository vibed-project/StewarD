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
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/vibed-project/StewarD/internal/api"
	"github.com/vibed-project/StewarD/internal/auth"
	"github.com/vibed-project/StewarD/internal/config"
	"github.com/vibed-project/StewarD/internal/export"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/mcpremote"
	"github.com/vibed-project/StewarD/internal/mcpserver"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/spiffe"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/postgres"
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
  stewardd serve  --config steward.yaml
      Serve as configured; mode: shared runs the multi-user service on
      Postgres with OIDC sign-in.
  stewardd mcp    --agent ID [--workspace ID] [--key-file PATH] [--db PATH]
      MCP over stdio for one client. The first run creates the client's key
      and registers it as pending; the user approves it once.
  stewardd mcp    --remote URL --key-file PATH [--workspace ID]
      MCP over stdio, relayed to a shared StewarD with a key issued in its
      web UI.
  stewardd ui     [--db PATH] [--addr 127.0.0.1:7474] [--open]
      Print the link that logs you in to the web UI.
  stewardd agents list | approve AGENT | add AGENT | revoke AGENT [--key FP]
      See and decide which agents may read your profile. approve and add
      ask you to confirm at a terminal.
  stewardd rules list [AGENT] | add AGENT --categories LIST | revoke AGENT
      Let an agent's suggestions be approved without asking you (style,
      preference, context or expectation entries only). add asks you to
      confirm at a terminal.
  stewardd ledger verify [--db PATH | --file EXPORT] [--head-seq N --head-hash HEX] [--json]
      Recompute the ledger hash chain, or every chain in an export file,
      offline. Exit status 1 if one is broken.
  stewardd import FILE [--db PATH]
      Bring an export into an empty profile (creates the database if
      there is none). Entries and ledgers come along; keys, grants and
      suggestions do not.
  stewardd forget ENTRY_ID [--db PATH]
      Remove an entry and every version of it for good. Asks you to
      confirm at a terminal.
  stewardd export [--db PATH] [--out FILE]
      Write all your data (every entry version, agents, grants, suggestions
      and the ledger) as one JSON file, to stdout or a new FILE.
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
	case "rules":
		err = cmdRules(ctx, args[1:], stdout, stderr)
	case "import":
		err = cmdImport(ctx, args[1:], stdout, stderr)
	case "forget":
		err = cmdForget(ctx, args[1:], stdout, stderr)
	case "export":
		err = cmdExport(ctx, args[1:], stdout, stderr)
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
	cfgPath := fs.String("config", "", "configuration file; required for shared mode (spec/shared-mode.md)")
	if err := parse(fs, args); err != nil {
		return err
	}
	set := setFlags(fs)
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if *cfgPath != "" {
		if set["addr"] {
			return usageError{"--addr and --config: set listen in the configuration file"}
		}
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			return usageError{err.Error()}
		}
		if cfg.Mode == config.ModeShared {
			if set["db"] {
				return usageError{"--db is for local mode; shared mode uses database in the configuration file"}
			}
			return serveShared(ctx, cfg, log)
		}
		*addr = cfg.Listen
	}
	if err := requireLoopback(*addr); err != nil {
		return usageError{err.Error()}
	}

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
	base := "http://" + ln.Addr().String()
	log.Info("stewardd serving", "mode", "local", "url", base, "mcp", base+"/mcp", "db", *dbPath, "admin_token", tokenPath, "version", version.Version)
	return serveOn(ctx, ln, withHealth(api.Guard(mux), st), nil, log, nil)
}

// serveShared runs the shared service (spec/shared-mode.md). Its only
// outbound calls are to the database and the OIDC issuer (ADR-0014).
func serveShared(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	dbURL, err := cfg.DatabaseURL()
	if err != nil {
		return err
	}
	secret, err := cfg.ClientSecret()
	if err != nil {
		return err
	}
	keys, err := cfg.Keys()
	if err != nil {
		return err
	}
	st, err := postgres.Open(ctx, dbURL, postgres.Options{Keys: keys})
	if errors.Is(err, postgres.ErrEncryption) || errors.Is(err, store.ErrNewerSchema) {
		return err // says what to do, without the URL
	}
	if err != nil {
		// The error may quote the URL, which holds the password.
		return errors.New("cannot open the database: check database in the configuration and that Postgres is reachable")
	}
	defer st.Close()
	if keys == nil {
		log.Warn("encryption at rest is off: profiles are stored as plain text; set encryption.key_file to encrypt them")
	} else {
		log.Info("encryption at rest is on", "master_key", keys.Primary())
		if err := encryptStored(ctx, st, log); err != nil {
			return fmt.Errorf("encrypt stored profiles: %w", err)
		}
	}
	roles := cfg.RoleConfig()
	login, err := auth.NewLogin(ctx, auth.Config{Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: secret,
		RedirectURL: cfg.PublicBase() + "/v1/auth/callback", GroupsClaim: cfg.OIDC.GroupsClaim, ExtraScopes: cfg.OIDC.ExtraScopes, Roles: roles}, st, time.Now)
	if err != nil {
		return err
	}
	runs, err := cfg.RunTokens()
	if err != nil {
		return err
	}
	apiHandler, err := api.NewShared(st, api.Shared{Login: login, Roles: roles, Runs: runs})
	if err != nil {
		return err
	}
	resolveSvc, propSvc := resolve.NewShared(st, runs), proposals.NewShared(st, runs)
	pdp, err := cfg.Policy()
	if err != nil {
		return err
	}
	if pdp != nil {
		// Only when configured: the default makes no authorization call (ADR-0022).
		resolveSvc.Policy, resolveSvc.Log = pdp, log
		log.Info("policy decision point is on", "url", pdp.BaseURL, "timeout", pdp.Timeout, "cache_ttl", pdp.CacheTTL, "batch", pdp.Batch)
	}
	mcpSrv, err := mcpserver.New(resolveSvc, propSvc, mcpserver.HTTPCaller())
	if err != nil {
		return err
	}
	var also <-chan error
	if cfg.SPIFFE != nil {
		stop, errc, err := serveSPIFFE(ctx, cfg, st, resolveSvc, propSvc, runs, log)
		if err != nil {
			return err
		}
		defer stop()
		also = errc
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", apiHandler)
	mux.Handle("/mcp", mcpserver.SharedHTTPHandler(mcpSrv))
	mux.Handle("/", webui.Handler())
	guarded, err := api.GuardShared(cfg.PublicURL, mux)
	if err != nil {
		return err
	}
	go housekeeping(ctx, login.Sessions(), st, log)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("stewardd serving", "mode", "shared", "listen", ln.Addr().String(), "public_url", cfg.PublicBase(),
		"mcp", cfg.PublicBase()+"/mcp", "issuer", cfg.OIDC.Issuer, "tls", cfg.TLS != nil, "version", version.Version)
	return serveOn(ctx, ln, withHealth(guarded, st), cfg.TLS, log, also)
}

// spiffeTimeout is how long start-up waits for the first X.509-SVID.
const spiffeTimeout = 30 * time.Second

// serveSPIFFE starts the mTLS listener for hiveD Keepers (ADR-0021): it
// serves /mcp, /healthz and /readyz with StewarD's X.509-SVID, to client
// SVIDs that are a trusted hive's Keeper. It returns a stop function and
// a channel with the listener's error, if it fails.
func serveSPIFFE(ctx context.Context, cfg config.Config, st *postgres.Store, rs *resolve.Service, ps *proposals.Service,
	runs *identity.RunTokens, log *slog.Logger) (func(), <-chan error, error) {
	socket, err := cfg.SPIFFESocket()
	if err != nil {
		return nil, nil, err
	}
	td, err := spiffeid.TrustDomainFromString(cfg.SPIFFE.TrustDomain)
	if err != nil {
		return nil, nil, err
	}
	peers := runs.SPIFFEIDs()
	allowed, err := spiffe.ParseIDs(peers)
	if err != nil {
		return nil, nil, err
	}
	src, id, err := spiffe.Open(ctx, socket, td, spiffeTimeout)
	if err != nil {
		return nil, nil, err
	}
	m, err := mcpserver.New(rs, ps, mcpserver.MTLSCaller())
	if err != nil {
		src.Close()
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", spiffe.PeerHandler(mcpserver.HeaderPeer, mcpserver.SharedHTTPHandler(m), log.Info))
	ln, err := net.Listen("tcp", cfg.SPIFFE.Listen)
	if err != nil {
		src.Close()
		return nil, nil, err
	}
	srv := &http.Server{Handler: withHealth(mux, st), TLSConfig: spiffe.ServerConfig(src, allowed), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	errc := make(chan error, 1)
	go func() {
		if err := srv.ServeTLS(ln, "", ""); !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("spiffe listener: %w", err)
		}
	}()
	log.Info("spiffe mTLS listener", "listen", ln.Addr().String(), "svid", id.String(), "peers", peers)
	return func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			_ = srv.Close()
		}
		src.Close()
	}, errc, nil
}

// encryptStored encrypts what is stored as plain text and moves data keys
// to the primary master key (spec/encryption.md, the pass).
func encryptStored(ctx context.Context, st *postgres.Store, log *slog.Logger) error {
	done, err := st.EncryptStored(ctx, func(r postgres.EncryptResult, owners int) {
		log.Info("encrypting stored profiles", "owners_done", r.Owners, "owners", owners, "rows", r.Rows)
	})
	if done.Owners > 0 {
		log.Info("encrypted stored profiles", "owners", done.Owners, "rows", done.Rows, "data_keys_rewrapped", done.Rewrapped)
	}
	return err
}

// housekeepingEvery is how often shared mode removes expired sessions and
// login states, and encrypts rows an older replica wrote as plain text.
const housekeepingEvery = 10 * time.Minute

func housekeeping(ctx context.Context, s auth.Sessions, st *postgres.Store, log *slog.Logger) {
	t := time.NewTicker(housekeepingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Cleanup(ctx); err != nil && ctx.Err() == nil {
				log.Warn("session cleanup failed", "err", err)
			}
			if err := encryptStored(ctx, st, log); err != nil && ctx.Err() == nil {
				log.Error("encrypting stored profiles failed", "err", err)
			}
		}
	}
}

type pinger interface{ Ping(context.Context) error }

// withHealth serves /healthz and /readyz outside the guard: probes
// address the pod, not the public host (spec/shared-mode.md#health).
// Their bodies name no internals.
func withHealth(next http.Handler, db pinger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		pctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(pctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "not ready\n")
			return
		}
		io.WriteString(w, "ok\n")
	})
	mux.Handle("/", next)
	return mux
}

// serveOn serves h on ln (with TLS if configured) until ctx is done.
// An error on also (another listener's) ends it too.
func serveOn(ctx context.Context, ln net.Listener, h http.Handler, tls *config.TLS, log *slog.Logger, also <-chan error) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() {
		if tls != nil {
			errc <- srv.ServeTLS(ln, tls.CertFile, tls.KeyFile)
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return err
	case err := <-also:
		_ = srv.Close()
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

// setFlags is the set of flags given on the command line.
func setFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// requireLoopback refuses to serve the unauthenticated M1 API beyond this
// machine.
func requireLoopback(addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("--addr %q: %v", addr, err)
	}
	if config.Loopback(addr) {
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
	remote := fs.String("remote", "", "URL of a shared StewarD: relay to it instead of opening a database")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *remote != "" {
		set := setFlags(fs)
		if set["agent"] || set["db"] {
			return usageError{"with --remote the key decides the agent and there is no local database; drop --agent and --db"}
		}
		return mcpRemote(ctx, *remote, *keyFile, *workspace, stderr)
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

// mcpRemote relays stdio to a shared StewarD (ADR-0014). The key file
// holds a key the user issued in the web UI; it is never created here.
func mcpRemote(ctx context.Context, remote, keyFile, workspace string, stderr io.Writer) error {
	u, err := url.Parse(remote)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && config.Loopback(u.Host))) {
		return usageError{fmt.Sprintf("--remote %q: use the https URL of the shared StewarD (http only for localhost)", remote)}
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/mcp"
	}
	if keyFile == "" {
		return usageError{"--remote needs --key-file: a file holding the key the StewarD web UI showed you"}
	}
	if workspace != "" && !profile.ValidID(workspace) {
		return usageError{fmt.Sprintf("--workspace %q: use letters, digits and . _ : - (at most 128)", workspace)}
	}
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return fmt.Errorf("--key-file: %w", err)
	}
	key, err := identity.ParseKey(string(b))
	if err != nil {
		return fmt.Errorf("--key-file %s does not hold a StewarD client key (stwd_...)", keyFile)
	}
	p := &mcpremote.Proxy{Endpoint: u.String(), Key: key, Workspace: workspace, Errors: stderr,
		Client: &http.Client{Timeout: 60 * time.Second}}
	return p.Run(ctx, os.Stdin, os.Stdout)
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
	file := fs.String("file", "", "verify the chains in this export file instead of the database")
	if err := parse(fs, args); err != nil {
		return false, err
	}
	if *file != "" && setFlags(fs)["db"] {
		return false, usageError{"--db and --file: give one"}
	}
	var expected *ledger.Head
	if *headSeq != 0 || *headHash != "" {
		if *headSeq < 1 || len(*headHash) != 64 {
			return false, usageError{"--head-seq (>= 1) and --head-hash (64 hex characters) must be given together"}
		}
		expected = &ledger.Head{Seq: *headSeq, Hash: strings.ToLower(*headHash)}
	}
	if *file != "" {
		return verifyExportFile(*file, expected, *asJSON, stdout)
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return false, fmt.Errorf("database %s: %w", *dbPath, err)
	}
	st, err := sqlite.Open(ctx, *dbPath, sqlite.Options{})
	if err != nil {
		return false, err
	}
	defer st.Close()
	s, err := export.VerifyStored(ctx, st, ownerID, expected)
	if err != nil {
		return false, err
	}
	r := s.Own
	if *asJSON {
		out := struct {
			ledger.Result
			Imported []importedResult `json:"imported,omitempty"`
		}{Result: r}
		for i, l := range s.Imported {
			out.Imported = append(out.Imported, importedResult{OwnerID: l.SourceOwnerID,
				ImportedAt: l.ImportedAt.UTC().Format(time.RFC3339), Result: s.Results[i]})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return !s.OK(), nil
	}
	switch {
	case !r.OK:
		fmt.Fprintf(stdout, "BROKEN at seq %d: %s\n%d records verified before the break.\n", r.Broken, r.Reason, r.Count)
	case r.Head == nil:
		fmt.Fprintln(stdout, "OK: the ledger is empty.")
	default:
		fmt.Fprintf(stdout, "OK: %d records verified.\nhead seq %d\nhead hash %s\n", r.Count, r.Head.Seq, r.Head.Hash)
	}
	for i, l := range s.Imported {
		c := s.Results[i]
		name := "imported ledger of " + l.SourceOwnerID
		switch {
		case !c.OK:
			fmt.Fprintf(stdout, "BROKEN %s at seq %d: %s\n%d records verified before the break.\n", name, c.Broken, c.Reason, c.Count)
		case c.Head == nil:
			fmt.Fprintf(stdout, "OK: %s is empty.\n", name)
		default:
			fmt.Fprintf(stdout, "OK: %s, %d records verified.\nhead seq %d\nhead hash %s\n", name, c.Count, c.Head.Seq, c.Head.Hash)
		}
	}
	if r.OK && r.Head != nil {
		fmt.Fprintln(stdout, "Keep the head somewhere else; passing it back with --head-seq/--head-hash detects removal of newer records.")
	}
	return !s.OK(), nil
}

// importedResult is one imported chain in ledger verify --json.
type importedResult struct {
	OwnerID    string `json:"owner_id"`
	ImportedAt string `json:"imported_at"`
	ledger.Result
}

func verifyExportFile(path string, expected *ledger.Head, asJSON bool, stdout io.Writer) (broken bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	rep, err := export.Verify(f, expected)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return !rep.OK, nil
	}
	if len(rep.Chains) == 0 {
		fmt.Fprintf(stdout, "OK: a %s export of %s; it holds no ledger.\n", rep.Space, rep.OwnerID)
		return false, nil
	}
	for _, c := range rep.Chains {
		name := "ledger of " + c.OwnerID
		if c.Imported {
			name = "imported ledger of " + c.OwnerID
		}
		switch {
		case !c.OK:
			fmt.Fprintf(stdout, "BROKEN %s at seq %d: %s\n%d records verified before the break.\n", name, c.Broken, c.Reason, c.Count)
		case c.Head == nil:
			fmt.Fprintf(stdout, "OK: %s is empty.\n", name)
		default:
			fmt.Fprintf(stdout, "OK: %s, %d records verified.\nhead seq %d\nhead hash %s\n", name, c.Count, c.Head.Seq, c.Head.Hash)
		}
	}
	return !rep.OK, nil
}

// ---- export

func cmdExport(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	fs, dbPath := newFlags("export", stderr)
	out := fs.String("out", "", "write to this new file (mode 0600) instead of stdout")
	if err := parse(fs, args); err != nil {
		return err
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("database %s: %w", *dbPath, err)
	}
	// The file is created before the export is recorded, so an existing
	// file does not leave an export event for nothing.
	w := stdout
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer func() {
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				os.Remove(*out)
			}
		}()
		w = f
	}
	st, err := sqlite.Open(ctx, *dbPath, sqlite.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	d, err := export.Build(ctx, st, export.Options{Mode: "local", Space: export.SpaceUser, OwnerID: ownerID,
		Client: ledger.ClientCLI, ServerVersion: version.Version, Now: time.Now()})
	if err != nil {
		return err
	}
	if err := export.Write(w, d); err != nil {
		return err
	}
	if *out != "" {
		fmt.Fprintf(stderr, "stewardd: wrote %s (entry versions: %d, ledger records: %d). It holds restricted entries in plain text; keep it like the database.\n",
			*out, len(d.EntryVersions), len(d.Ledger.Events))
	}
	return nil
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
