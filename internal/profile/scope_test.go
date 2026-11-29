package profile

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseScope(t *testing.T) {
	tests := []struct {
		in       string
		want     Scope
		wantRank int
		wantErr  string
	}{
		{in: "org", want: OrgScope(), wantRank: 1},
		{in: "team", want: TeamScope(), wantRank: 2},
		{in: "user", want: UserScope(), wantRank: 3},
		{in: "workspace:kontor", want: WorkspaceScope("kontor"), wantRank: 4},
		{in: "agent:claude-code", want: AgentScope("claude-code"), wantRank: 5},
		{in: "agent:spiffe:x.y_z-1", want: AgentScope("spiffe:x.y_z-1"), wantRank: 5},
		{in: "", wantErr: "unknown kind"},
		{in: "global", wantErr: "unknown kind"},
		{in: "USER", wantErr: "unknown kind"},
		{in: "user:max", wantErr: "takes no id"},
		{in: "agent", wantErr: "needs an id"},
		{in: "agent:", wantErr: "needs an id"},
		{in: "workspace:has space", wantErr: "needs an id"},
		{in: "agent:" + strings.Repeat("a", 129), wantErr: "needs an id"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseScope(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseScope(%q) error = %v, want %q", tt.in, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseScope(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseScope(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
			if got.Rank() != tt.wantRank {
				t.Errorf("Rank() = %d, want %d", got.Rank(), tt.wantRank)
			}
			if got.String() != tt.in {
				t.Errorf("String() = %q, want %q", got.String(), tt.in)
			}
		})
	}
}

func TestScopeJSON(t *testing.T) {
	b, err := json.Marshal(AgentScope("codex"))
	if err != nil || string(b) != `"agent:codex"` {
		t.Fatalf("marshal = %s, %v", b, err)
	}
	var s Scope
	if err := json.Unmarshal([]byte(`"workspace:w1"`), &s); err != nil || s != WorkspaceScope("w1") {
		t.Fatalf("unmarshal = %+v, %v", s, err)
	}
	if err := json.Unmarshal([]byte(`"nope"`), &s); err == nil {
		t.Fatal("unmarshal of invalid scope succeeded")
	}
	if _, err := json.Marshal(Scope{}); err == nil {
		t.Fatal("marshal of zero scope succeeded")
	}
}
