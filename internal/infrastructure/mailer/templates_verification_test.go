package mailer

import (
	"strings"
	"testing"
)

func TestRenderEmailVerification(t *testing.T) {
	link := "https://app.example/verify-email?token=abc123"
	subject, body, err := Render(TemplateEmailVerification, "zh", map[string]string{
		"VerifyURL":    link,
		"ExpiresHours": "24",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(subject, "验证") {
		t.Fatalf("subject=%q, want the Chinese verification title", subject)
	}
	if !strings.Contains(body, link) || !strings.Contains(body, "24") {
		t.Fatalf("body must carry the link and the expiry:\n%s", body)
	}

	// Unknown locales fall back to en.
	_, bodyEN, err := Render(TemplateEmailVerification, "fr", map[string]string{
		"VerifyURL":    link,
		"ExpiresHours": "24",
	})
	if err != nil {
		t.Fatalf("render en fallback: %v", err)
	}
	if !strings.Contains(bodyEN, link) {
		t.Fatalf("fallback body must carry the link:\n%s", bodyEN)
	}
}

func TestRenderEmailVerificationRequiresLink(t *testing.T) {
	if _, _, err := Render(TemplateEmailVerification, "zh", map[string]string{
		"ExpiresHours": "24",
	}); err == nil {
		t.Fatal("a payload without the verification link must fail the render")
	}
}
