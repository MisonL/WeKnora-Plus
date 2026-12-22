package handler

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestValidateTenantAPIKeyAgentBinding(t *testing.T) {
	tests := []struct {
		name       string
		agentID    string
		agent      *types.CustomAgent
		err        error
		wantReject bool
	}{
		{
			name:    "empty binding is allowed",
			agentID: "  ",
		},
		{
			name:    "agent of the workspace is allowed",
			agentID: "agent-a",
			agent:   &types.CustomAgent{ID: "agent-a", TenantID: 7},
		},
		{
			name:       "unknown agent is rejected",
			agentID:    "agent-missing",
			err:        service.ErrAgentNotFound,
			wantReject: true,
		},
		{
			name:       "agent of another workspace is rejected",
			agentID:    "agent-b",
			agent:      &types.CustomAgent{ID: "agent-b", TenantID: 8},
			wantReject: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := &stubAgentService{get: func(_ context.Context, id string) (*types.CustomAgent, error) {
				if tc.agent != nil && id == tc.agent.ID {
					return tc.agent, nil
				}
				return nil, tc.err
			}}
			err := validateTenantAPIKeyAgentBinding(context.Background(), svc, 7, tc.agentID)
			if tc.wantReject {
				if err == nil {
					t.Fatal("expected the binding to be rejected")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
