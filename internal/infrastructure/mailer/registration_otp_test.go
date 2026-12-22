package mailer

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegistrationOTPTemplates(t *testing.T) {
	vars := map[string]string{"Code": "001234", "ExpiresMinutes": "10"}
	subjects := make(map[string]bool)
	for _, locale := range []string{"zh-CN", "en-US", "zh-TW", "ja-JP", "ko-KR", "ru-RU"} {
		subject, body, err := Render(TemplateRegistrationOTP, locale, vars)
		require.NoError(t, err, locale)
		require.NotEmpty(t, subject, locale)
		require.Contains(t, body, vars["Code"], locale)
		require.Contains(t, body, vars["ExpiresMinutes"], locale)
		subjects[subject] = true
	}
	require.Len(t, subjects, 6, "all six locales must have localized templates")
	wantSubject, wantBody, err := Render(TemplateRegistrationOTP, "en-US", vars)
	require.NoError(t, err)
	for _, locale := range []string{"fr-FR", "", "de-DE,de;q=0.9"} {
		subject, body, err := Render(TemplateRegistrationOTP, locale, vars)
		require.NoError(t, err)
		require.Equal(t, wantSubject, subject)
		require.Equal(t, wantBody, body)
	}
	_, _, err = Render(TemplateRegistrationOTP, "en-US", map[string]string{"ExpiresMinutes": "10"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), vars["Code"])
}

func TestRegistrationOTPLocaleFallbackKeepsExistingTemplates(t *testing.T) {
	vars := map[string]string{"ResetURL": "https://example.com/reset", "ExpiresMinutes": "10"}
	for _, locale := range []string{"zh", "en", "ja-JP", "ko-KR", "ru-RU", "fr-FR"} {
		subject, body, err := Render(TemplatePasswordReset, locale, vars)
		require.NoError(t, err)
		require.NotEmpty(t, subject)
		require.Contains(t, body, vars["ResetURL"])
	}
}
