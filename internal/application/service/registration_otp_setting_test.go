package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type registrationOTPSettingFaultRepo struct {
	registrationSettingRepo
	err error
}

func (r *registrationOTPSettingFaultRepo) Get(context.Context, string) (*types.SystemSetting, error) {
	return r.row, r.err
}

func TestRegistrationOTPSettingSavedValueAndFaults(t *testing.T) {
	repo := &registrationOTPSettingFaultRepo{}
	svc := &systemSettingService{repo: repo, cache: make(map[string]*types.SystemSetting)}
	ctx := context.Background()
	enabled, err := RegistrationOTPEnabled(ctx, svc)
	require.NoError(t, err)
	require.False(t, enabled)
	for _, value := range []bool{true, false, true} {
		_, err := svc.Update(ctx, RegistrationOTPSettingKey, value)
		require.NoError(t, err)
		enabled, err = RegistrationOTPEnabled(ctx, svc)
		require.NoError(t, err)
		require.Equal(t, value, enabled, "save must be effective without restart")
	}
	for _, value := range []any{"true", nil, 1} {
		require.Error(t, validateRegistryEntry(RegistrationOTPSettingKey, value))
	}
	for _, raw := range []string{"null", `"true"`, "invalid"} {
		repo.row = &types.SystemSetting{Key: RegistrationOTPSettingKey, Value: types.JSON(raw)}
		_, err := RegistrationOTPEnabled(ctx, svc)
		require.Error(t, err, "a corrupt setting must fail closed")
	}
	repo.err = errors.New("storage unavailable")
	_, err = RegistrationOTPEnabled(ctx, svc)
	require.Error(t, err, "a cached value must not mask storage failure")
}
