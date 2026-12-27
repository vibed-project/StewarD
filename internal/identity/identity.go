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

// maxKeyLen caps a presented key before it is parsed; longer is
// malformed. A hiveD run token may be up to maxRunTokenBytes.
const maxKeyLen = 256

// Caller is the party a resolve is for, as the transport saw it. Whether
// it is verified is decided by resolve from Key (ADR-0006, spec/access.md).
type Caller struct {
	// AgentID is the agent the caller names. Over stdio it comes from
	// --agent and the key must belong to it. Over HTTP (AgentFromKey) it
	// is only a label, used when no registered key is presented.
	AgentID      string
	AgentFromKey bool
	WorkspaceID  string // optional, selects workspace:<id> entries
	Client       string // client or tool name, display only
	SessionID    string // transport session, display only
	Key          string // presented client key, "" if none
	// Peer is the SPIFFE ID of the mTLS peer, set only by the mTLS
	// listener from the verified certificate (ADR-0021); "" elsewhere.
	Peer string
}

// Validate checks the caller's fields. A missing or malformed Key is not
// an error: resolve records it as a denied read.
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
	if len(c.Key) > maxKeyLen && !(IsRunToken(c.Key) && len(c.Key) <= maxRunTokenBytes) {
		p = append(p, "key is too long")
	}
	if len(p) > 0 {
		return fmt.Errorf("invalid caller: %s", strings.Join(p, "; "))
	}
	return nil
}
