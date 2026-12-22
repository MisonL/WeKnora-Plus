package mailer

import (
	"fmt"
	"strings"
	"text/template"
)

// Template names accepted by Render.
const (
	TemplateTest              = "test"
	TemplateInvitation        = "invitation"
	TemplatePasswordReset     = "password_reset"
	TemplateVerificationCode  = "verification_code"
	TemplateRegistrationOTP   = "registration_email_otp"
	TemplateEmailVerification = "email_verification"
	TemplateNotice            = "notice"
)

// templateContent holds one localized subject/body pair. Subjects and bodies
// are plain text; variables are substituted with text/template, and callers
// must not pass markup.
type templateContent struct {
	subject string
	body    string
}

// templates is the built-in catalog. Templates can provide six locales or
// the legacy zh/en translations, with English as the final fallback.
var templates = map[string]map[string]templateContent{
	TemplateTest: {
		"zh": {
			subject: "WeKnora-Plus 邮件配置测试",
			body: `这是一封来自 {{.Brand}} 的测试邮件。
收到这封邮件说明 {{.Channel}} 配置可用。

发送时间：{{.SentAt}}`,
		},
		"en": {
			subject: "WeKnora-Plus email configuration test",
			body: `This is a test message from {{.Brand}}.
Receiving it means the {{.Channel}} configuration works.

Sent at: {{.SentAt}}`,
		},
	},
	TemplateInvitation: {
		"zh": {
			subject: "{{.InviterName}} 邀请你加入 {{.TenantName}}",
			body: `{{.InviterName}} 邀请你加入空间「{{.TenantName}}」。

登录后展开左侧菜单，从用户入口的「我的邀请」中接受：
{{.InviteURL}}

邀请有效期至 {{.ExpiresAt}}。若非你本人预期，请忽略本邮件。`,
		},
		"en": {
			subject: "{{.InviterName}} invited you to join {{.TenantName}}",
			body: `{{.InviterName}} invited you to join the workspace "{{.TenantName}}".

After signing in, open the notification menu and accept the invitation under "My invitations":
{{.InviteURL}}

The invitation is valid until {{.ExpiresAt}}. If you did not expect this, ignore this email.`,
		},
	},
	TemplatePasswordReset: {
		"zh": {
			subject: "重置你的 {{.Brand}} 密码",
			body: `我们收到了重置你账号密码的请求。

点击以下链接设置新密码：
{{.ResetURL}}

链接 {{.ExpiresMinutes}} 分钟内有效，且只能使用一次。若非你本人操作，请忽略本邮件，你的密码不会被修改。`,
		},
		"en": {
			subject: "Reset your {{.Brand}} password",
			body: `We received a request to reset your account password.

Open the link below to choose a new password:
{{.ResetURL}}

The link is valid for {{.ExpiresMinutes}} minutes and can be used once.
If you did not request this, ignore this email; your password stays unchanged.`,
		},
	},
	TemplateVerificationCode: {
		"zh-CN": {
			subject: "{{.Brand}} 验证码",
			body: `你的验证码是：{{.Code}}

{{.ExpiresMinutes}} 分钟内有效。请勿将验证码转发给他人。若非你本人操作，请忽略本邮件。`,
		},
		"zh-TW": {
			subject: "{{.Brand}} 驗證碼",
			body: `你的驗證碼是：{{.Code}}

{{.ExpiresMinutes}} 分鐘內有效。請勿將驗證碼轉發給他人。若非你本人操作，請忽略本郵件。`,
		},
		"en-US": {
			subject: "Your {{.Brand}} verification code",
			body: `Your verification code is: {{.Code}}

It expires in {{.ExpiresMinutes}} minutes. Never share this code. If you did not request it, ignore this email.`,
		},
		"ja-JP": {
			subject: "{{.Brand}} 認証コード",
			body: `認証コードは次のとおりです：{{.Code}}

{{.ExpiresMinutes}} 分間有効です。認証コードを他の人に転送しないでください。心当たりがない場合は、このメールを無視してください。`,
		},
		"ko-KR": {
			subject: "{{.Brand}} 인증 코드",
			body: `인증 코드는 다음과 같습니다: {{.Code}}

{{.ExpiresMinutes}}분 동안 유효합니다. 인증 코드를 다른 사람에게 전달하지 마세요. 본인이 요청하지 않았다면 이 이메일을 무시하세요.`,
		},
		"ru-RU": {
			subject: "Код подтверждения {{.Brand}}",
			body: `Ваш код подтверждения: {{.Code}}

Действует {{.ExpiresMinutes}} минут. Не передавайте код другим. Если вы не запрашивали его, проигнорируйте это письмо.`,
		},
	},
	TemplateRegistrationOTP: {
		"zh-CN": {
			subject: "{{.Brand}} 注册邮箱验证码",
			body: `你请求了邮箱注册验证码。

验证码：{{.Code}}

验证码将在 {{.ExpiresMinutes}} 分钟后失效。请勿转发给他人。若非你本人操作，请忽略本邮件。`,
		},
		"zh-TW": {
			subject: "{{.Brand}} 註冊信箱驗證碼",
			body: `你要求取得信箱註冊驗證碼。

驗證碼：{{.Code}}

驗證碼將在 {{.ExpiresMinutes}} 分鐘後失效。請勿轉發給他人。若非你本人操作，請忽略本郵件。`,
		},
		"en-US": {
			subject: "{{.Brand}} registration email code",
			body: `You requested a one-time email code for registration.

Code: {{.Code}}

It expires in {{.ExpiresMinutes}} minutes. Never share it. If you did not request it, ignore this email.`,
		},
		"ja-JP": {
			subject: "{{.Brand}} 登録メール確認コード",
			body: `メール登録用の確認コードがリクエストされました。

コード：{{.Code}}

コードは {{.ExpiresMinutes}} 分後に期限切れになります。他の人に共有しないでください。心当たりがない場合は、このメールを無視してください。`,
		},
		"ko-KR": {
			subject: "{{.Brand}} 가입 이메일 인증 코드",
			body: `이메일 가입 인증 코드가 요청되었습니다.

코드: {{.Code}}

코드는 {{.ExpiresMinutes}}분 후 만료됩니다. 다른 사람과 공유하지 마세요. 요청하지 않았다면 이 이메일을 무시하세요.`,
		},
		"ru-RU": {
			subject: "Код подтверждения почты для регистрации в {{.Brand}}",
			body: `Запрошен одноразовый код для регистрации по электронной почте.

Код: {{.Code}}

Срок действия — {{.ExpiresMinutes}} минут. Не сообщайте код другим. Если вы его не запрашивали, проигнорируйте это письмо.`,
		},
	},
	TemplateEmailVerification: {
		"zh": {
			subject: "验证你的 {{.Brand}} 邮箱地址",
			body: `请点击以下链接验证你的邮箱地址，验证完成后即可登录：
{{.VerifyURL}}

链接 {{.ExpiresHours}} 小时内有效，且只能使用一次。若非你本人注册，请忽略本邮件。`,
		},
		"en": {
			subject: "Verify your {{.Brand}} email address",
			body: `Open the link below to verify your email address. Once verified, you can sign in:
{{.VerifyURL}}

The link is valid for {{.ExpiresHours}} hours and can be used once.
If you did not create this account, ignore this email.`,
		},
	},
	TemplateNotice: {
		"zh": {
			subject: "{{.Title}}",
			body:    `{{.Body}}`,
		},
		"en": {
			subject: "{{.Title}}",
			body:    `{{.Body}}`,
		},
	},
}

// defaultBrand is substituted for {{.Brand}} when the caller does not set it.
const defaultBrand = "WeKnora-Plus"

// templateRequiredVars lists the variables a template cannot render
// meaningfully without. A message that reaches delivery missing one of
// these is a bad payload, not a transient failure: an invitation with an
// empty link or a code mail with an empty code must fail the render so the
// queue can stop retrying instead of emailing garbage.
var templateRequiredVars = map[string][]string{
	TemplateInvitation:        {"TenantName", "InviterName", "InviteURL", "ExpiresAt"},
	TemplatePasswordReset:     {"ResetURL", "ExpiresMinutes"},
	TemplateVerificationCode:  {"Code", "ExpiresMinutes"},
	TemplateRegistrationOTP:   {"Code", "ExpiresMinutes"},
	TemplateEmailVerification: {"VerifyURL", "ExpiresHours"},
	TemplateNotice:            {"Title", "Body"},
}

// Render resolves a template + locale into a subject and plain-text body.
// Unknown template names fail; unknown locales fall back to en. Missing
// required variables fail as well.
func Render(name, locale string, vars map[string]string) (subject, body string, err error) {
	byLocale, ok := templates[name]
	if !ok {
		return "", "", fmt.Errorf("unknown mail template %q", name)
	}
	normalizedLocale := normalizeLocale(locale)
	content, ok := byLocale[normalizedLocale]
	if !ok {
		if strings.HasPrefix(normalizedLocale, "zh-") {
			content = byLocale["zh"]
		} else {
			content = byLocale["en"]
		}
	}

	data := make(map[string]string, len(vars)+1)
	for k, v := range vars {
		data[k] = v
	}
	if _, ok := data["Brand"]; !ok {
		data["Brand"] = defaultBrand
	}
	for _, reqVar := range templateRequiredVars[name] {
		if strings.TrimSpace(data[reqVar]) == "" {
			return "", "", fmt.Errorf("mail template %q requires variable %q", name, reqVar)
		}
	}

	render := func(field, text string) (string, error) {
		tpl, err := template.New(field).Option("missingkey=zero").Parse(text)
		if err != nil {
			return "", fmt.Errorf("parse %s template %q: %w", name, field, err)
		}
		var out strings.Builder
		if err := tpl.Execute(&out, data); err != nil {
			return "", fmt.Errorf("render %s template %q: %w", name, field, err)
		}
		return out.String(), nil
	}
	subject, err = render("subject", content.subject)
	if err != nil {
		return "", "", err
	}
	// A variable carrying a line break (e.g. a tenant name with "\n")
	// would inject headers into the subject; reject it here so the bad
	// payload is permanent instead of failing every retry at send time.
	if strings.ContainsAny(subject, "\r\n") {
		return "", "", fmt.Errorf("mail template %q rendered a subject with line breaks", name)
	}
	body, err = render("body", content.body)
	if err != nil {
		return "", "", err
	}
	return subject, body, nil
}

// normalizeLocale maps the first requested language to a supported locale.
func normalizeLocale(locale string) string {
	lower := strings.ToLower(strings.TrimSpace(locale))
	switch {
	case strings.HasPrefix(lower, "zh-tw"):
		return "zh-TW"
	case strings.HasPrefix(lower, "zh"):
		return "zh-CN"
	case strings.HasPrefix(lower, "ja"):
		return "ja-JP"
	case strings.HasPrefix(lower, "ko"):
		return "ko-KR"
	case strings.HasPrefix(lower, "ru"):
		return "ru-RU"
	case strings.HasPrefix(lower, "en"):
		return "en-US"
	}
	return "en-US"
}
