package profile

import (
	"errors"
	"testing"
)

func TestCheckOwner(t *testing.T) {
	tests := []struct {
		owner string
		scope Scope
		sens  Sensitivity
		ok    bool
	}{
		{"local", OrgScope(), SensitivityRestricted, true},
		{"local", AgentScope("a"), SensitivityNormal, true},
		{"org", OrgScope(), SensitivityNormal, true},
		{"org", OrgScope(), SensitivityPublic, true},
		{"org", OrgScope(), SensitivityRestricted, false},
		{"org", TeamScope(), SensitivityNormal, false},
		{"org", UserScope(), SensitivityNormal, false},
		{"team:platform", TeamScope(), SensitivityNormal, true},
		{"team:platform", TeamScope(), SensitivityRestricted, false},
		{"team:platform", OrgScope(), SensitivityNormal, false},
		{"team:platform", UserScope(), SensitivityNormal, false},
		{"user:abc", UserScope(), SensitivityRestricted, true},
		{"user:abc", WorkspaceScope("w"), SensitivityNormal, true},
		{"user:abc", AgentScope("a"), SensitivityNormal, true},
		{"user:abc", OrgScope(), SensitivityNormal, false},
		{"user:abc", TeamScope(), SensitivityNormal, false},
	}
	for _, tt := range tests {
		err := CheckOwner(tt.owner, tt.scope, tt.sens)
		if (err == nil) != tt.ok || (err != nil && !errors.Is(err, ErrInvalid)) {
			t.Errorf("CheckOwner(%s, %s, %s) = %v, want ok=%v", tt.owner, tt.scope, tt.sens, err, tt.ok)
		}
	}
	if TeamOwner("platform") != "team:platform" {
		t.Error("TeamOwner")
	}
}
