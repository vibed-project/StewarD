// Package identity describes who is calling StewarD.
//
// Client keys (keys.go, ADR-0006) make identity verifiable: a key is
// minted on first stdio connect or issued by the user, stored only as a
// hash, and approved once. Self-reported names (client, session) are for
// display only; nothing authorizes on them.
package identity

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/vibed-project/StewarD/internal/profile"
)

// MaxClientLen caps the self-reported client and session strings.
const MaxClientLen = 128

// Caller is the party a resolve is for.
type Caller struct {
	AgentID     string // selects agent:<id> entries
	WorkspaceID string // optional, selects workspace:<id> entries
	Client      string // client or tool name, display only
	SessionID   string // transport session, display only
	Verified    bool   // false in M1
}

// Unverified builds an M1 caller from self-reported values.
func Unverified(agentID, workspaceID, client, sessionID string) Caller {
	return Caller{AgentID: agentID, WorkspaceID: workspaceID, Client: client, SessionID: sessionID}
}

// Validate checks the caller's fields.
func (c Caller) Validate() error {
	var p []string
	if !profile.ValidID(c.AgentID) {
		p = append(p, fmt.Sprintf("agent id %q is missing or malformed", c.AgentID))
	}
	if c.WorkspaceID != "" && !profile.ValidID(c.WorkspaceID) {
		p = append(p, fmt.Sprintf("workspace id %q is malformed", c.WorkspaceID))
	}
	for name, v := range map[string]string{"client": c.Client, "session id": c.SessionID} {
		if utf8.RuneCountInString(v) > MaxClientLen {
			p = append(p, fmt.Sprintf("%s is longer than %d characters", name, MaxClientLen))
		}
	}
	if len(p) > 0 {
		return fmt.Errorf("invalid caller: %s", strings.Join(p, "; "))
	}
	return nil
}
