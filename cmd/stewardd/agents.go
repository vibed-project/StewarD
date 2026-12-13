package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

// Interactive input. Tests replace these; approving and issuing keys from
// the CLI needs a terminal so an agent's non-interactive shell tool cannot
// approve itself (ADR-0008).
var (
	stdin           io.Reader = os.Stdin
	stdinIsTerminal           = func() bool {
		fi, err := os.Stdin.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
)

const agentsUsage = `usage:
  stewardd agents list    [--db PATH] [--json]
  stewardd agents approve AGENT [--db PATH]     (interactive: type the key fingerprint)
  stewardd agents add     AGENT [--db PATH]     (interactive: issues a key for an HTTP client)
  stewardd agents revoke  AGENT [--key FINGERPRINT] [--db PATH]`

func cmdAgents(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usageError{agentsUsage}
	}
	sub, rest := args[0], args[1:]
	fs, dbPath := newFlags("agents "+sub, stderr)
	asJSON := fs.Bool("json", false, "print JSON (list)")
	keyFP := fs.String("key", "", "revoke only the key with this fingerprint (revoke)")
	// Flags may follow the agent id: take the first non-flag argument.
	var agent string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		agent, rest = rest[0], rest[1:]
	}
	if err := parse(fs, rest); err != nil {
		return err
	}
	switch sub {
	case "list":
		if agent != "" {
			return usageError{fmt.Sprintf("unexpected argument %q", agent)}
		}
	case "approve", "add", "revoke":
		if agent == "" {
			return usageError{fmt.Sprintf("stewardd agents %s needs an agent id\n%s", sub, agentsUsage)}
		}
	default:
		return usageError{fmt.Sprintf("unknown agents command %q\n%s", sub, agentsUsage)}
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("database %s: %w (has StewarD run yet?)", *dbPath, err)
	}
	st, err := sqlite.Open(ctx, *dbPath, sqlite.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	svc := consent.New(st, ownerID)

	switch sub {
	case "list":
		return agentsList(ctx, svc, *asJSON, stdout)
	case "approve":
		return agentsApprove(ctx, svc, agent, stdout)
	case "add":
		return agentsAdd(ctx, svc, agent, stdout)
	default:
		return agentsRevoke(ctx, svc, st, agent, *keyFP, stdout)
	}
}

func agentsList(ctx context.Context, svc *consent.Service, asJSON bool, stdout io.Writer) error {
	as, err := svc.Agents(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"agents": as})
	}
	if len(as) == 0 {
		fmt.Fprintln(stdout, "No agents yet. A client shows up here the first time it connects.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tSTATUS\tKEYS\tGRANT\tREADS\tREFUSED\tLAST SEEN")
	for _, a := range as {
		var keys []string
		for _, k := range a.Keys {
			keys = append(keys, identity.FormatFingerprint(k.Fingerprint)+" "+string(k.Status))
		}
		grant := "-"
		if g := a.ActiveGrant; g != nil {
			var cats []string
			for _, c := range g.Categories {
				cats = append(cats, string(c))
			}
			grant = strings.Join(cats, ",")
			if g.IncludeRestricted {
				grant += " +restricted"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n", a.AgentID, a.Status, orDash(strings.Join(keys, "; ")), grant,
			a.Reads, a.Attempts, a.LastSeen.Local().Format(time.DateTime))
	}
	return tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

var errNoTerminal = errors.New("this needs you at a terminal: run it yourself, not through an agent or a pipe")

// confirm asks a question on the terminal and returns the trimmed answer.
// It refuses without a terminal.
func confirm(stdout io.Writer, question string) (string, error) {
	if !stdinIsTerminal() {
		return "", errNoTerminal
	}
	fmt.Fprint(stdout, question)
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("no answer: %w", err)
	}
	return strings.TrimSpace(line), nil
}

// normFingerprint lowercases and removes dashes and spaces.
func normFingerprint(s string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(s)))
}

func agentsApprove(ctx context.Context, svc *consent.Service, agent string, stdout io.Writer) error {
	a, err := svc.Agent(ctx, agent)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no agent %q; it appears after its first connect", agent)
	}
	if err != nil {
		return err
	}
	var pending []store.ClientKey
	for _, k := range a.Keys {
		if k.Status == store.KeyPending {
			pending = append(pending, k)
		}
	}
	if len(pending) == 0 {
		return fmt.Errorf("agent %q has no key waiting for approval", agent)
	}
	if !stdinIsTerminal() {
		return errNoTerminal
	}
	fmt.Fprintf(stdout, "Agent %q has %d key(s) waiting. Type the fingerprint your agent shows you\n", agent, len(pending))
	fmt.Fprintln(stdout, "(in its StewarD answer or when it starts); only a key that matches is approved.")
	ans, err := confirm(stdout, "Fingerprint to approve: ")
	if err != nil {
		return err
	}
	for _, k := range pending {
		if ans != "" && normFingerprint(ans) == k.Fingerprint {
			_, g, err := svc.ApproveKey(ctx, k.ID, nil)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Approved key %s for %q. Grant %s: %s.\n", identity.FormatFingerprint(k.Fingerprint), agent, g.ID, grantText(g.Categories))
			fmt.Fprintln(stdout, "Narrow the grant in the UI (stewardd ui) if this agent should see less.")
			return nil
		}
	}
	return fmt.Errorf("no waiting key of %q has fingerprint %q; nothing was approved", agent, ans)
}

func grantText[T ~string](cats []T) string {
	var s []string
	for _, c := range cats {
		s = append(s, string(c))
	}
	return strings.Join(s, ", ")
}

func agentsAdd(ctx context.Context, svc *consent.Service, agent string, stdout io.Writer) error {
	if !stdinIsTerminal() {
		return errNoTerminal
	}
	fmt.Fprintf(stdout, "This creates an approved key for %q with the default grant (all categories except restricted entries).\n", agent)
	ans, err := confirm(stdout, "Type the agent id again to confirm: ")
	if err != nil {
		return err
	}
	if ans != agent {
		return errors.New("the agent id did not match; nothing was created")
	}
	secret, k, err := svc.IssueKey(ctx, agent)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nKey for %q (fingerprint %s). StewarD keeps only a hash; copy it now:\n\n  %s\n\n", agent, identity.FormatFingerprint(k.Fingerprint), secret)
	fmt.Fprintln(stdout, "Send it with every request to /mcp as:  Authorization: Bearer <key>")
	return nil
}

func agentsRevoke(ctx context.Context, svc *consent.Service, st *sqlite.Store, agent, fp string, stdout io.Writer) error {
	if fp == "" {
		if err := svc.RevokeAgent(ctx, agent); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("no agent %q", agent)
			}
			return err
		}
		fmt.Fprintf(stdout, "Revoked all keys, the grant and any approval rule of %q. Its next resolve gets nothing.\n", agent)
		return nil
	}
	keys, err := st.ListKeys(ctx, ownerID, agent)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.Fingerprint == normFingerprint(fp) {
			if _, err := svc.RevokeKey(ctx, k.ID); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Revoked key %s of %q.\n", identity.FormatFingerprint(k.Fingerprint), agent)
			return nil
		}
	}
	return fmt.Errorf("agent %q has no key with fingerprint %q", agent, fp)
}

// ---- ui

func cmdUI(args []string, stdout, stderr io.Writer) error {
	fs, dbPath := newFlags("ui", stderr)
	addr := fs.String("addr", "127.0.0.1:7474", "address stewardd serve listens on")
	open := fs.Bool("open", false, "open the link in the default browser")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := requireLoopback(*addr); err != nil {
		return usageError{err.Error()}
	}
	path := adminTokenPath(*dbPath)
	token, _, err := identity.LoadOrCreateSecret(path, identity.AdminTokenPrefix, identity.MintAdminToken)
	if err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(*addr)
	url := "http://" + net.JoinHostPort(host, port) + "/#login=" + token
	fmt.Fprintln(stdout, url)
	fmt.Fprintln(stderr, "This link logs you in to StewarD; do not share it. `stewardd serve` must be running.")
	if *open {
		name, args := "xdg-open", []string{url}
		if runtime.GOOS == "darwin" {
			name = "open"
		}
		if err := exec.Command(name, args...).Start(); err != nil {
			return fmt.Errorf("open the browser: %w", err)
		}
	}
	return nil
}
