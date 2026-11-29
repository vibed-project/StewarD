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
		{"minimal", Unverified("claude-code", "", "", ""), ""},
		{"full", Unverified("claude-code", "kontor", "Claude Code", "s-1"), ""},
		{"missing agent", Unverified("", "", "", ""), "agent id"},
		{"malformed agent", Unverified("has space", "", "", ""), "agent id"},
		{"malformed workspace", Unverified("a", "bad/ws", "", ""), "workspace id"},
		{"long client", Unverified("a", "", long, ""), "client"},
		{"long session", Unverified("a", "", "", long), "session id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.c.Validate()
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
	if Unverified("a", "", "", "").Verified {
		t.Error("Unverified caller is marked verified")
	}
}
