package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

const rulesUsage = `usage:
  stewardd rules list   [AGENT] [--db PATH] [--json]
  stewardd rules add    AGENT --categories LIST [--kinds create,update] [--scopes agent]
                        [--daily-cap 10] [--expires-in DURATION] [--db PATH]   (interactive)
  stewardd rules revoke AGENT [--db PATH]`

// cmdRules manages approval rules (ADR-0019). Creating one needs a
// terminal, like approving a key, so an agent cannot approve its own
// suggestions in advance.
func cmdRules(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usageError{rulesUsage}
	}
	sub, rest := args[0], args[1:]
	fs, dbPath := newFlags("rules "+sub, stderr)
	asJSON := fs.Bool("json", false, "print JSON (list)")
	cats := fs.String("categories", "", "comma-separated: style, preference, context, expectation (add)")
	kinds := fs.String("kinds", "create,update", "comma-separated: create, update (add)")
	scopes := fs.String("scopes", "agent", "comma-separated: agent, workspace:*, user (add)")
	dailyCap := fs.Int("daily-cap", rules.DefaultDailyCap, "approvals in any 24 hours, 1 to 50 (add)")
	expiresIn := fs.String("expires-in", "", "the rule ends after this long, for example 30d or 12h (add)")
	var agent string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		agent, rest = rest[0], rest[1:]
	}
	if err := parse(fs, rest); err != nil {
		return err
	}
	switch sub {
	case "list":
	case "add", "revoke":
		if agent == "" {
			return usageError{fmt.Sprintf("stewardd rules %s needs an agent id\n%s", sub, rulesUsage)}
		}
	default:
		return usageError{fmt.Sprintf("unknown rules command %q\n%s", sub, rulesUsage)}
	}
	var in rules.Input
	if sub == "add" {
		if *cats == "" {
			return usageError{"stewardd rules add needs --categories, for example --categories style,preference"}
		}
		in = rules.Input{AgentID: agent, Kinds: splitList(*kinds), Categories: splitList(*cats),
			Scopes: splitList(*scopes), DailyCap: *dailyCap}
		if *expiresIn != "" {
			d, err := parseDays(*expiresIn)
			if err != nil || d <= 0 {
				return usageError{fmt.Sprintf("--expires-in %q: want a duration such as 30d or 12h", *expiresIn)}
			}
			t := time.Now().Add(d)
			in.ExpiresAt = &t
		}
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
		return rulesList(ctx, svc, agent, *asJSON, stdout)
	case "add":
		return rulesAdd(ctx, svc, in, stdout)
	default:
		return rulesRevoke(ctx, svc, st, agent, stdout)
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseDays is time.ParseDuration that also takes whole days ("30d").
func parseDays(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, err
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func ruleStatus(v consent.RuleView) string {
	switch {
	case v.Active:
		return "active"
	case v.RevokedAt != nil:
		return "revoked"
	default:
		return "expired"
	}
}

func rulesList(ctx context.Context, svc *consent.Service, agent string, asJSON bool, stdout io.Writer) error {
	rs, err := svc.Rules(ctx, agent)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"rules": rs})
	}
	if len(rs) == 0 {
		fmt.Fprintln(stdout, "No rules. Every suggestion waits for you; stewardd rules add AGENT makes one.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tSTATUS\tKINDS\tCATEGORIES\tSCOPES\tLAST 24H\tEXPIRES\tLAST USED")
	for _, v := range rs {
		exp, last := "-", "-"
		if v.ExpiresAt != nil {
			exp = v.ExpiresAt.Local().Format(time.DateTime)
		}
		if v.LastUsedAt != nil {
			last = v.LastUsedAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%s\t%s\n", v.AgentID, ruleStatus(v), grantText(v.Kinds),
			grantText(v.Categories), grantText(v.Scopes), v.Approved24h, v.DailyCap, exp, last)
	}
	return tw.Flush()
}

func rulesAdd(ctx context.Context, svc *consent.Service, in rules.Input, stdout io.Writer) error {
	// Validate before asking, so a typo is not confirmed first.
	r, err := rules.New(in, "check", ownerID, time.Now())
	if err != nil {
		return err
	}
	if !stdinIsTerminal() {
		return errNoTerminal
	}
	var kinds, cats, scopes []string
	for _, k := range r.Kinds {
		kinds = append(kinds, string(k))
	}
	for _, c := range r.Categories {
		cats = append(cats, string(c))
	}
	for _, p := range r.Scopes {
		scopes = append(scopes, map[rules.Pattern]string{
			rules.PatternOwnAgent:     "its own scope (agent:" + r.AgentID + ")",
			rules.PatternAnyWorkspace: "any workspace",
			rules.PatternUser:         "your user scope",
		}[p])
	}
	fmt.Fprintf(stdout, "Suggestions from %q will be approved without asking you if they\n", r.AgentID)
	fmt.Fprintf(stdout, "  - %s an entry\n  - of category %s\n  - in %s\n  - that is not restricted,\n",
		joinOr(kinds), joinOr(cats), joinOr(scopes))
	fmt.Fprintf(stdout, "up to %d in any 24 hours", r.DailyCap)
	if r.ExpiresAt != nil {
		fmt.Fprintf(stdout, ", until %s", r.ExpiresAt.Local().Format(time.DateTime))
	}
	fmt.Fprintln(stdout, ". Boundaries and deletes always wait for you.")
	if slices.Contains(r.Scopes, rules.PatternUser) {
		fmt.Fprintln(stdout, "\nWarning: user entries reach every agent. With the user scope, whatever this agent")
		fmt.Fprintln(stdout, "is told can change what all your other agents see.")
	}
	fmt.Fprintln(stdout, "\nThis replaces the agent's current rule, if it has one.")
	ans, err := confirm(stdout, "Type the agent id again to confirm: ")
	if err != nil {
		return err
	}
	if ans != r.AgentID {
		return errors.New("the agent id did not match; no rule was created")
	}
	v, err := svc.SetRule(ctx, in)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no agent %q with a key that is pending or approved; nothing was created", in.AgentID)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Rule %s is active for %q; stewardd rules revoke %s ends it.\n", v.ID, v.AgentID, v.AgentID)
	return nil
}

// joinOr joins words as "a", "a or b", "a, b or c".
func joinOr(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

func rulesRevoke(ctx context.Context, svc *consent.Service, st *sqlite.Store, agent string, stdout io.Writer) error {
	r, err := st.CurrentRule(ctx, ownerID, agent)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("agent %q has no rule to revoke", agent)
	}
	if _, err := svc.RevokeRule(ctx, r.ID); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Revoked rule %s of %q. Its suggestions wait for you again.\n", r.ID, agent)
	return nil
}
