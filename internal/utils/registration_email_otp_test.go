package utils

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegistrationOTPComparison(t *testing.T) {
	salt := "e3cb7b107932bd2adba74bdb74ab15ad"
	hash := HashRegistrationOTPCode(salt, "001234")
	require.Len(t, hash, 64)
	require.NotEqual(t, "001234", hash)
	require.NotEqual(t, hash, HashRegistrationOTPCode("different-salt", "001234"))
	for _, candidate := range []string{"", "1234", "001235", "0012340", "00123x", "００１２３４"} {
		require.False(t, CompareRegistrationOTP(salt, candidate, hash), "malformed or wrong code accepted")
	}
	require.True(t, CompareRegistrationOTP(salt, "001234", hash))
	require.False(t, CompareRegistrationOTP("different-salt", "001234", hash))
	require.False(t, CompareRegistrationOTP(salt, "001234", "malformed"))
	require.Equal(t, HashRegistrationOTPAddress("applicant@example.com"), HashRegistrationOTPAddress(" Applicant@Example.COM "))
}
