package types

import (
	"context"
	"testing"
)

func TestEnforceTenantAPIKeyAgentBinding(t *testing.T) {
	tests := []struct {
		name         string
		scope        *TenantAPIKeyScope
		agentID      string
		sourceTenant uint64
		want         string
		wantErr      bool
	}{
		{
			name:    "unscoped caller passes through",
			agentID: "agent-a",
			want:    "agent-a",
		},
		{
			name:    "unbound key passes through",
			scope:   &TenantAPIKeyScope{},
			agentID: "agent-b",
			want:    "agent-b",
		},
		{
			name:  "bound key without agent falls back to the binding",
			scope: &TenantAPIKeyScope{AgentID: "agent-a"},
			want:  "agent-a",
		},
		{
			name:    "bound key may use its own agent",
			scope:   &TenantAPIKeyScope{AgentID: "agent-a"},
			agentID: "agent-a",
			want:    "agent-a",
		},
		{
			name:    "binding is trimmed on both sides",
			scope:   &TenantAPIKeyScope{AgentID: " agent-a "},
			agentID: "agent-a",
			want:    "agent-a",
		},
		{
			name:    "bound key rejects another agent",
			scope:   &TenantAPIKeyScope{AgentID: "agent-a"},
			agentID: "agent-b",
			wantErr: true,
		},
		{
			name:         "bound key rejects a shared agent selection",
			scope:        &TenantAPIKeyScope{AgentID: "agent-a"},
			agentID:      "agent-a",
			sourceTenant: 42,
			wantErr:      true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.scope != nil {
				ctx = WithTenantAPIKeyScope(ctx, *tc.scope)
			}
			got, err := EnforceTenantAPIKeyAgentBinding(ctx, tc.agentID, tc.sourceTenant)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got agent %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("effective agent = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTenantAPIKeyScopeNormalizeKeepsAgentBinding(t *testing.T) {
	scope := TenantAPIKeyScope{AgentID: " agent-a "}.Normalize()
	if scope.AgentID != "agent-a" {
		t.Fatalf("Normalize() agent = %q, want agent-a", scope.AgentID)
	}
	if !scope.IsAgentRestricted() {
		t.Fatal("bound scope must report an agent restriction")
	}
	if (TenantAPIKeyScope{}).IsAgentRestricted() {
		t.Fatal("unbound scope must not report an agent restriction")
	}
}
