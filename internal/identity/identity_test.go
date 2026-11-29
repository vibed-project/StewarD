package identity

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	long := strings.Repeat("x", MaxClientLen+1)
	tests := []struct {
		name    string
		c       Caller
		wantErr string
	}{
		{"minimal", Caller{AgentID: "claude-code"}, ""},
		{"full", Caller{AgentID: "claude-code", WorkspaceID: "kontor", Client: "Claude Code", SessionID: "s-1", Key: "stwd_x"}, ""},
		{"missing agent", Caller{}, "agent id"},
		{"malformed agent", Caller{AgentID: "has space"}, "agent id"},
		{"malformed workspace", Caller{AgentID: "a", WorkspaceID: "bad/ws"}, "workspace id"},
		{"long client", Caller{AgentID: "a", Client: long}, "client"},
		{"long session", Caller{AgentID: "a", SessionID: long}, "session id"},
		{"long key", Caller{AgentID: "a", Key: strings.Repeat("k", 300)}, "key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.c.Validate()
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
