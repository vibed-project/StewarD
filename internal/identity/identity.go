// Package identity describes who is calling StewarD.
//
// M1 has no verified identity: the agent id comes from the client's launch
// configuration or a request header, and Verified is always false
// (ADR-0005). Nothing may authorize on an unverified Caller; it only
// selects the agent scope and labels the ledger. M2 adds client keys.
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
