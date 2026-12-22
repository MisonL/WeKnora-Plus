package mail

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

type fakeSettings struct {
	interfaces.SystemSettingService
	strs  map[string]string
	ints  map[string]int64
	bools map[string]bool
}

func (f *fakeSettings) GetString(_ context.Context, key, _ string, def string) string {
	if v, ok := f.strs[key]; ok {
		return v
	}
	return def
}

func (f *fakeSettings) GetInt(_ context.Context, key, _ string, def int64) int64 {
	if v, ok := f.ints[key]; ok {
		return v
	}
	return def
}

func (f *fakeSettings) GetBool(_ context.Context, key, _ string, def bool) bool {
	if v, ok := f.bools[key]; ok {
		return v
	}
	return def
}

func configuredSettings() *fakeSettings {
	return &fakeSettings{
		strs: map[string]string{
			"mail.smtp.host":     "smtp.example.com",
			"mail.smtp.from":     "bot@example.com",
			"mail.smtp.security": "starttls",
		},
		ints:  map[string]int64{"mail.smtp.port": 587, "mail.smtp.timeout_seconds": 15},
		bools: map[string]bool{"mail.enabled": true},
	}
}

type sentMail struct {
	to      string
	subject string
	body    string
}

type fakeSender struct {
	err  error
	sent []sentMail
	cfgs []mailer.Config
}

func (f *fakeSender) Send(_ context.Context, cfg mailer.Config, msg mailer.Message) error {
	f.cfgs = append(f.cfgs, cfg)
	// Keep the fake honest about the real sender's entry check: an
	// incomplete config must surface as a config-category failure.
	if err := cfg.Validate(); err != nil {
		return &mailer.SendError{Category: mailer.CategoryConfig, Err: err}
	}
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentMail{to: msg.To, subject: msg.Subject, body: msg.Body})
	return nil
}

type fakeEnqueuer struct {
	tasks []*asynq.Task
	opts  [][]asynq.Option
}

func (f *fakeEnqueuer) Enqueue(task *asynq.Task, options ...asynq.Option) (*asynq.TaskInfo, error) {
	f.tasks = append(f.tasks, task)
	f.opts = append(f.opts, options)
	return &asynq.TaskInfo{}, nil
}

func newTestService(settings *fakeSettings) (*Service, *fakeSender, *fakeEnqueuer) {
	sender := &fakeSender{}
	enqueuer := &fakeEnqueuer{}
	svc := NewService(settings, enqueuer)
	svc.sender = sender
	return svc, sender, enqueuer
}

func TestSendTestBypassesSwitchAndDelivers(t *testing.T) {
	settings := configuredSettings()
	settings.bools["mail.enabled"] = false
	svc, sender, _ := newTestService(settings)

	if err := svc.SendTest(context.Background(), "ops@example.com"); err != nil {
		t.Fatalf("send test: %v", err)
	}
	if len(sender.sent) != 1 || sender.sent[0].to != "ops@example.com" {
		t.Fatalf("expected one test delivery, got %+v", sender.sent)
	}
	if !strings.Contains(sender.sent[0].body, "SMTP") {
		t.Fatalf("test template body missing: %q", sender.sent[0].body)
	}
	status := svc.Status()
	if !status.Configured || status.SentTotal != 1 || status.LastSuccessAt == "" {
		t.Fatalf("unexpected status: %+v", status)
	}
}

func TestSendNowRespectsDisabledSwitch(t *testing.T) {
	settings := configuredSettings()
	settings.bools["mail.enabled"] = false
	svc, sender, _ := newTestService(settings)

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err != nil {
		t.Fatalf("disabled send must be a no-op, got %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("sender must not be called while disabled: %+v", sender.sent)
	}
}

func TestConfigDecryptsStoredPassword(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "6162636465666768696a6b6c6d6e6f706162636465666768696a6b6c6d6e6f70")
	cipher, err := utils.EncryptAESGCM("smtp-pass", utils.GetAESKey())
	if err != nil {
		t.Fatal(err)
	}
	settings := configuredSettings()
	settings.strs["mail.smtp.username"] = "bot"
	settings.strs["mail.smtp.password"] = cipher
	svc, sender, _ := newTestService(settings)

	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := sender.cfgs[0].Password; got != "smtp-pass" {
		t.Fatalf("config must decrypt the stored password, got %q", got)
	}
}

func TestDeliveryFailureIsClassifiedAndRedacted(t *testing.T) {
	settings := configuredSettings()
	settings.strs["mail.smtp.username"] = "bot"
	settings.strs["mail.smtp.password"] = "hunter2-secret"
	svc, sender, _ := newTestService(settings)
	// A hostile reply that echoes the credentials and the recipient, the
	// way a verbose relay would. Both must be scrubbed before the error
	// reaches the handler response or the asynq failure log.
	sender.err = &mailer.SendError{
		Category: mailer.CategoryAuth,
		Err:      errors.New("535 rejected password hunter2-secret for u@example.com"),
	}

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err == nil {
		t.Fatal("expected a delivery error")
	}
	if got := classify(err); got != mailer.CategoryAuth {
		t.Fatalf("category: %q", got)
	}
	if strings.Contains(err.Error(), "hunter2-secret") {
		t.Fatal("error must never contain the SMTP password")
	}
	if strings.Contains(err.Error(), "u@example.com") {
		t.Fatal("error must never contain the raw recipient address")
	}
	if !strings.Contains(err.Error(), "u***@example.com") {
		t.Fatalf("the recipient must stay correlatable in masked form, got %q", err.Error())
	}
	status := svc.Status()
	if status.FailedTotal != 1 || status.LastError != mailer.CategoryAuth {
		t.Fatalf("status: %+v", status)
	}
}

func TestMaskAddress(t *testing.T) {
	cases := []struct{ in, want string }{
		{"u@example.com", "u***@example.com"},
		{"ops@sub.example.com", "o***@sub.example.com"},
		{`"Ops Desk" <ops@example.com>`, "o***@example.com"},
		{"not-an-address", "***"},
		{"@example.com", "***"},
		{"", "***"},
	}
	for _, tc := range cases {
		if got := maskAddress(tc.in); got != tc.want {
			t.Fatalf("maskAddress(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRateLimitPerDomain(t *testing.T) {
	settings := configuredSettings()
	settings.ints["mail.rate_limit_per_domain_hour"] = 2
	svc, sender, _ := newTestService(settings)
	fixed := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixed }

	msg := func(to string) interfaces.MailMessage {
		return interfaces.MailMessage{To: to, Template: mailer.TemplateTest}
	}
	for i, to := range []string{"a@corp.com", "b@corp.com"} {
		if err := svc.SendNow(context.Background(), msg(to)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	err := svc.SendNow(context.Background(), msg("c@corp.com"))
	if got := classify(err); got != "rate_limited" {
		t.Fatalf("expected rate_limited, got %v", err)
	}
	// Other domains are unaffected.
	if err := svc.SendNow(context.Background(), msg("d@other.com")); err != nil {
		t.Fatalf("other domain: %v", err)
	}
	// A new window reopens the cap.
	fixed = fixed.Add(rateWindow)
	if err := svc.SendNow(context.Background(), msg("e@corp.com")); err != nil {
		t.Fatalf("after window: %v", err)
	}
	if len(sender.sent) != 4 {
		t.Fatalf("deliveries: %d", len(sender.sent))
	}
}

func TestEnqueueAsyncDisabledNoop(t *testing.T) {
	settings := configuredSettings()
	settings.bools["mail.enabled"] = false
	svc, _, enqueuer := newTestService(settings)

	if err := svc.EnqueueAsync(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateInvitation,
	}); err != nil {
		t.Fatal(err)
	}
	if len(enqueuer.tasks) != 0 {
		t.Fatalf("disabled mail must not enqueue: %d", len(enqueuer.tasks))
	}
}

func TestEnqueueAsyncSchedulesTypedTask(t *testing.T) {
	settings := configuredSettings()
	svc, _, enqueuer := newTestService(settings)

	msg := interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateInvitation, Locale: "zh",
		Vars: map[string]string{
			"TenantName": "T", "InviterName": "I",
			"InviteURL": "https://x", "ExpiresAt": "tomorrow",
		},
	}
	if err := svc.EnqueueAsync(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if len(enqueuer.tasks) != 1 {
		t.Fatalf("tasks: %d", len(enqueuer.tasks))
	}
	task := enqueuer.tasks[0]
	if task.Type() != types.TypeMailSend {
		t.Fatalf("task type: %s", task.Type())
	}
	var decoded interfaces.MailMessage
	if err := json.Unmarshal(task.Payload(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.To != msg.To || decoded.Template != msg.Template {
		t.Fatalf("payload: %+v", decoded)
	}
}

// Bearer-bearing vars must not reach the queue in plaintext; the worker
// unseals them before rendering.
func TestEnqueueAsyncSealsBearerVars(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	t.Setenv("JWT_SECRET", "unit-test-seal-secret-0123456789")
	settings := configuredSettings()
	svc, sender, enqueuer := newTestService(settings)

	msg := interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh",
		Vars: map[string]string{
			"ResetURL":       "https://nora.example.com/reset-password?token=topsecret-token",
			"ExpiresMinutes": "30",
		},
		SealVars: true,
	}
	if err := svc.EnqueueAsync(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if len(enqueuer.tasks) != 1 {
		t.Fatalf("tasks: %d", len(enqueuer.tasks))
	}
	payload := string(enqueuer.tasks[0].Payload())
	if strings.Contains(payload, "topsecret-token") {
		t.Fatalf("plaintext bearer token reached the task payload: %s", payload)
	}
	var decoded interfaces.MailMessage
	if err := json.Unmarshal(enqueuer.tasks[0].Payload(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Vars) != 0 || !strings.HasPrefix(decoded.SealedVars, "enc:v1:") {
		t.Fatalf("payload must carry only the sealed envelope: %+v", decoded)
	}
	// The worker side must decrypt and deliver the real link.
	if err := svc.HandleSend(context.Background(), enqueuer.tasks[0]); err != nil {
		t.Fatalf("sealed task must still deliver: %v", err)
	}
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].body, "topsecret-token") {
		t.Fatalf("worker did not unseal the vars: %+v", sender.sent)
	}
}

// Without either secret the enqueue fails closed instead of falling back
// to a plaintext payload.
func TestEnqueueAsyncSealWithoutKeyFailsClosed(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	t.Setenv("JWT_SECRET", "")
	settings := configuredSettings()
	svc, _, enqueuer := newTestService(settings)

	err := svc.EnqueueAsync(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset,
		Vars:     map[string]string{"ResetURL": "https://x/?token=t", "ExpiresMinutes": "30"},
		SealVars: true,
	})
	if err == nil {
		t.Fatal("sealing without a key must fail")
	}
	if len(enqueuer.tasks) != 0 {
		t.Fatalf("a failed seal must not enqueue anything: %d", len(enqueuer.tasks))
	}
}

func TestHandleSendBehaviour(t *testing.T) {
	// Enabled: delivers.
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)
	taskPayload, _ := json.Marshal(interfaces.MailMessage{To: "u@example.com", Template: mailer.TemplateTest})
	if err := svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, taskPayload)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("deliveries: %d", len(sender.sent))
	}

	// Disabled: drops without error.
	settings.bools["mail.enabled"] = false
	if err := svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, taskPayload)); err != nil {
		t.Fatalf("disabled handle: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatal("disabled handler must not deliver")
	}

	// Unknown template: skip retries.
	settings.bools["mail.enabled"] = true
	badPayload, _ := json.Marshal(interfaces.MailMessage{To: "u@example.com", Template: "nope"})
	err := svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, badPayload))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("unknown template must skip retry, got %v", err)
	}
}

func TestHandleSendSkipsRetryOnPermanentErrors(t *testing.T) {
	settings := configuredSettings()
	svc, _, _ := newTestService(settings)

	// Invalid recipient: permanent payload error.
	badTo, _ := json.Marshal(interfaces.MailMessage{To: "not-an-address", Template: mailer.TemplateTest})
	err := svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, badTo))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("invalid recipient must skip retry, got %v", err)
	}

	// Missing required template variables: permanent payload error.
	missingVars, _ := json.Marshal(interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset,
	})
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, missingVars))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("missing required variables must skip retry, got %v", err)
	}

	// Transient classification (auth) keeps the retry budget.
	svc2, sender2, _ := newTestService(configuredSettings())
	sender2.err = &mailer.SendError{Category: mailer.CategoryAuth, Err: errors.New("535 rejected")}
	okPayload, _ := json.Marshal(interfaces.MailMessage{To: "u@example.com", Template: mailer.TemplateTest})
	err = svc2.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, okPayload))
	if err == nil || errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("auth failures must stay retryable, got %v", err)
	}

	// SMTP misconfiguration is repairable: the task must keep retrying so
	// an operator can fix host/from inside the retry window.
	broken := configuredSettings()
	broken.strs["mail.smtp.host"] = ""
	svc3, _, _ := newTestService(broken)
	err = svc3.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, okPayload))
	if err == nil || errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("config failures must stay retryable, got %v", err)
	}
	if got := classify(err); got != mailer.CategoryConfig {
		t.Fatalf("config failures must keep the config category, got %v", err)
	}
}

func TestInvalidRecipientDoesNotConsumeQuota(t *testing.T) {
	settings := configuredSettings()
	settings.ints["mail.rate_limit_per_domain_hour"] = 1
	svc, sender, _ := newTestService(settings)

	// Several bad addresses in the same domain must not use up the window.
	for i := 0; i < 3; i++ {
		err := svc.SendNow(context.Background(), interfaces.MailMessage{
			To: "broken@@corp.com", Template: mailer.TemplateTest,
		})
		if got := classify(err); got != mailer.CategoryConfig {
			t.Fatalf("bad address %d: expected config, got %v", i, err)
		}
	}
	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "a@corp.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("first valid send must fit the quota: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("deliveries: %d", len(sender.sent))
	}
}

func TestAddressDomainNormalizesDisplayNames(t *testing.T) {
	cases := map[string]string{
		"ops@corp.com":              "corp.com",
		`"Ops Desk" <ops@Corp.com>`: "corp.com",
		"ops@CORP.COM":              "corp.com",
		"broken":                    "",
	}
	for in, want := range cases {
		if got := addressDomain(in); got != want {
			t.Fatalf("addressDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnqueueAsyncPassesQueueOptions(t *testing.T) {
	settings := configuredSettings()
	svc, _, enqueuer := newTestService(settings)

	err := svc.EnqueueAsync(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(enqueuer.opts) != 1 {
		t.Fatalf("enqueue options: %d", len(enqueuer.opts))
	}
	got := map[asynq.OptionType]interface{}{}
	for _, opt := range enqueuer.opts[0] {
		got[opt.Type()] = opt.Value()
	}
	if q := got[asynq.QueueOpt]; q != types.QueueSync {
		t.Fatalf("queue option: %v", q)
	}
	if r := got[asynq.MaxRetryOpt]; r != maxRetry {
		t.Fatalf("max retry option: %v", r)
	}
	if tmo := got[asynq.TimeoutOpt]; tmo != taskTimeout {
		t.Fatalf("timeout option: %v", tmo)
	}
}

func TestScrubSendErrorMasksBothAddressForms(t *testing.T) {
	settings := configuredSettings()
	settings.strs["mail.smtp.password"] = "hunter2-secret"
	svc, sender, _ := newTestService(settings)
	sender.err = &mailer.SendError{
		Category: mailer.CategoryProtocol,
		Err:      errors.New(`501 bad recipient <"Ops Desk" <ops@example.com>>` + " (bare ops@example.com)"),
	}

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: `"Ops Desk" <ops@example.com>`, Template: mailer.TemplateTest,
	})
	if err == nil {
		t.Fatal("expected a delivery error")
	}
	for _, form := range []string{`"Ops Desk" <ops@example.com>`, "ops@example.com"} {
		if strings.Contains(err.Error(), form) {
			t.Fatalf("error must not contain %q, got %q", form, err.Error())
		}
	}
	if !strings.Contains(err.Error(), "o***@example.com") {
		t.Fatalf("masked recipient missing: %q", err.Error())
	}
	if got := classify(err); got != mailer.CategoryProtocol {
		t.Fatalf("classification lost: %q", got)
	}
}

func TestUndecryptablePasswordIsConfigFailure(t *testing.T) {
	// The ciphertext is produced with one key and the service runs with a
	// different one (a key rotation that left the settings row behind).
	t.Setenv("SYSTEM_AES_KEY", "3132333435363738393031323334353637383930313233343536373839303132")
	settings := configuredSettings()
	settings.strs["mail.smtp.username"] = "bot"
	cipher, err := utils.EncryptAESGCM("smtp-pass", utils.GetAESKey())
	if err != nil {
		t.Fatal(err)
	}
	// Rotate the key so the ciphertext no longer decrypts.
	t.Setenv("SYSTEM_AES_KEY", "6162636465666768696a6b6c6d6e6f706162636465666768696a6b6c6d6e6f70")
	settings.strs["mail.smtp.password"] = cipher
	svc, sender, _ := newTestService(settings)

	err = svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if got := classify(err); got != mailer.CategoryConfig {
		t.Fatalf("decrypt failures must classify as config, got %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatal("nothing may be delivered with an undecryptable password")
	}

	// The async path must stay retryable: an operator rotating the key back
	// or storing a fresh ciphertext inside the retry window can still save
	// the message, so this is not a permanent payload error.
	payload, _ := json.Marshal(interfaces.MailMessage{To: "u@example.com", Template: mailer.TemplateTest})
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, payload))
	if err == nil || errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("decrypt failures must stay retryable, got %v", err)
	}
}

func TestDeliveryErrorScrubsTemplateVariables(t *testing.T) {
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)
	// A relay echoing the body must not leak the tenant/inviter names into
	// the persisted failure text.
	sender.err = &mailer.SendError{
		Category: mailer.CategoryProtocol,
		Err:      errors.New("554 rejected message from 测试空间 invited by Alice"),
	}

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateInvitation, Locale: "zh",
		Vars: map[string]string{
			"TenantName": "测试空间", "InviterName": "Alice",
			"InviteURL": "https://x/login", "ExpiresAt": "2026-12-16 09:00 UTC",
		},
	})
	if err == nil {
		t.Fatal("expected a delivery error")
	}
	for _, leak := range []string{"测试空间", "Alice"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error must not contain template variable %q: %q", leak, err.Error())
		}
	}
	if got := classify(err); got != mailer.CategoryProtocol {
		t.Fatalf("classification lost: %q", got)
	}
}

func TestConfigFailureDoesNotConsumeQuota(t *testing.T) {
	settings := configuredSettings()
	settings.ints["mail.rate_limit_per_domain_hour"] = 1
	settings.strs["mail.smtp.host"] = ""
	svc, sender, _ := newTestService(settings)

	msg := interfaces.MailMessage{To: "a@corp.com", Template: mailer.TemplateTest}
	for i := 0; i < 2; i++ {
		err := svc.SendNow(context.Background(), msg)
		if got := classify(err); got != mailer.CategoryConfig {
			t.Fatalf("attempt %d: expected config, got %v", i, err)
		}
	}
	// After the operator repairs the host, the first real send still fits
	// the hourly quota because failed config attempts never counted.
	settings.strs["mail.smtp.host"] = "smtp.example.com"
	if err := svc.SendNow(context.Background(), msg); err != nil {
		t.Fatalf("repaired config must send within quota: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("deliveries: %d", len(sender.sent))
	}
}

// A relay that echoes the body can embed one variable's value inside
// another's (the inviter name inside the tenant name). Masking must not
// depend on map iteration order: with sequential in-place replacements a
// short value replaced first breaks the longer value's later match and
// leaves a fragment in the persisted failure text.
func TestDeliveryErrorScrubsOverlappingVariables(t *testing.T) {
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)
	sender.err = &mailer.SendError{
		Category: mailer.CategoryProtocol,
		Err:      errors.New("554 rejected message from Alice 合同归档 invited by Alice"),
	}
	vars := map[string]string{
		"TenantName": "Alice 合同归档", "InviterName": "Alice",
		"InviteURL": "https://x/login", "ExpiresAt": "2026-12-16 09:00 UTC",
	}
	// Map iteration order is randomized per call; 32 rounds make a
	// luck-dependent pass (order alone decides the outcome) practically
	// impossible.
	for i := 0; i < 32; i++ {
		err := svc.SendNow(context.Background(), interfaces.MailMessage{
			To: "u@example.com", Template: mailer.TemplateInvitation, Locale: "zh", Vars: vars,
		})
		if err == nil {
			t.Fatal("expected a delivery error")
		}
		for _, leak := range []string{"Alice", "合同归档"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("round %d: error must not contain %q: %q", i, leak, err.Error())
			}
		}
	}
}

// ctxEnqueuer models *asynq.Client: the real client implements
// EnqueueContext, and the mail service must prefer it so the caller's
// budget actually bounds the Redis round-trip instead of letting the
// client run on context.Background().
type ctxEnqueuer struct {
	plainCalls int
	ctxCalls   int
}

func (f *ctxEnqueuer) Enqueue(*asynq.Task, ...asynq.Option) (*asynq.TaskInfo, error) {
	f.plainCalls++
	return &asynq.TaskInfo{}, nil
}

func (f *ctxEnqueuer) EnqueueContext(ctx context.Context, _ *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	f.ctxCalls++
	<-ctx.Done()
	return nil, ctx.Err()
}

// Touching spans are not an overlap: an address right after a masked
// name must keep its own first-char+domain mask instead of collapsing
// into a bare marker that also swallows the diagnostic domain.
func TestScrubSendErrorKeepsMaskOfAdjacentAddress(t *testing.T) {
	err := scrubSendError(&mailer.SendError{
		Category: mailer.CategoryProtocol,
		Err:      errors.New("550 Aliceu@example.com rejected"),
	}, "u@example.com", nil, map[string]string{"InviterName": "Alice"})
	if got := err.Error(); !strings.Contains(got, "@example.com") {
		t.Fatalf("adjacent masks must not swallow the domain mask: %q", got)
	}
}

func TestEnqueueAsyncHonoursCallerDeadline(t *testing.T) {
	settings := configuredSettings()
	enqueuer := &ctxEnqueuer{}
	svc := NewService(settings, enqueuer)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := svc.EnqueueAsync(ctx, interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateInvitation, Locale: "zh",
		Vars: map[string]string{
			"TenantName": "T", "InviterName": "I",
			"InviteURL": "https://x", "ExpiresAt": "tomorrow",
		},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("enqueue must honour the caller deadline, got %v", err)
	}
	if enqueuer.ctxCalls != 1 || enqueuer.plainCalls != 0 {
		t.Fatalf("expected EnqueueContext to be used: ctx=%d plain=%d", enqueuer.ctxCalls, enqueuer.plainCalls)
	}
}

// A sealed payload whose outer recipient/template was altered after sealing
// must be rejected as a permanent error and never delivered.
func TestHandleSendRejectsTamperedSealedMetadata(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	t.Setenv("JWT_SECRET", "unit-test-seal-secret-0123456789")
	settings := configuredSettings()
	svc, sender, enqueuer := newTestService(settings)

	if err := svc.EnqueueAsync(context.Background(), interfaces.MailMessage{
		To: "victim@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh",
		Vars:     map[string]string{"ResetURL": "https://x/?token=t", "ExpiresMinutes": "30"},
		SealVars: true,
	}); err != nil {
		t.Fatal(err)
	}
	var tampered map[string]any
	if err := json.Unmarshal(enqueuer.tasks[0].Payload(), &tampered); err != nil {
		t.Fatal(err)
	}
	tampered["to"] = "attacker@example.com"
	raw, err := json.Marshal(tampered)
	if err != nil {
		t.Fatal(err)
	}
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, raw))
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a tampered recipient must be a permanent error, got %v", err)
	}
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("tampered metadata cannot be fixed by retrying: %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("a tampered task must not deliver anything: %+v", sender.sent)
	}
}

// A sealed value that decrypts to the branch-only flat-Vars shape (never
// shipped in a release) must be rejected, not delivered: accepting it would
// restore the pre-binding redirect hole for old ciphertext that outlives the
// upgrade.
func TestHandleSendRejectsUnboundSealedShape(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	t.Setenv("JWT_SECRET", "unit-test-seal-secret-0123456789")
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)

	flat, err := json.Marshal(map[string]string{
		"ResetURL": "https://x/reset-password?token=legacy-token", "ExpiresMinutes": "30",
	})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := utils.EncryptAESGCM(string(flat), utils.TaskPayloadSealKey())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh",
		SealedVars: sealed,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, payload))
	if err == nil || !errors.Is(err, asynq.SkipRetry) ||
		!strings.Contains(err.Error(), "not a recognized envelope") {
		t.Fatalf("an unbound sealed shape must be a permanent error, got %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("an unbound sealed task must not deliver anything: %+v", sender.sent)
	}

	// A value without the enc:v1: prefix can never become an envelope
	// either; it must archive immediately instead of burning the retry
	// budget on a rotated key that cannot help it.
	unsealed, err := json.Marshal(interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh",
		SealedVars: "not-an-envelope",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, unsealed))
	if err == nil || !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("a payload without the enc:v1: prefix must skip retry, got %v", err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("a prefixless sealed task must not deliver anything: %+v", sender.sent)
	}
}

// --- 企业微信应用邮箱 transport -----------------------------------------

type fakeWeComSender struct {
	err  error
	sent []sentMail
	cfgs []mailer.WeComConfig
}

func (f *fakeWeComSender) Send(_ context.Context, cfg mailer.WeComConfig, msg mailer.Message) error {
	f.cfgs = append(f.cfgs, cfg)
	// Mirror the real sender's entry check: an incomplete config must
	// surface as a config-category failure.
	if err := cfg.Validate(); err != nil {
		return &mailer.SendError{Category: mailer.CategoryConfig, Err: err}
	}
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentMail{to: msg.To, subject: msg.Subject, body: msg.Body})
	return nil
}

func wecomSettings() *fakeSettings {
	return &fakeSettings{
		strs: map[string]string{
			"mail.transport":          "wecom",
			"mail.wecom.corp_id":      "ww123",
			"mail.wecom.agent_secret": "wecom-secret",
		},
		ints:  map[string]int64{"mail.wecom.timeout_seconds": 15},
		bools: map[string]bool{"mail.enabled": true},
	}
}

func newWeComTestService(settings *fakeSettings) (*Service, *fakeSender, *fakeWeComSender) {
	smtp := &fakeSender{}
	wecom := &fakeWeComSender{}
	svc := NewService(settings, &fakeEnqueuer{})
	svc.sender = smtp
	svc.wecom = wecom
	return svc, smtp, wecom
}

func TestWeComTransportDeliversWithoutSMTPConfig(t *testing.T) {
	svc, smtp, wecom := newWeComTestService(wecomSettings())

	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(wecom.sent) != 1 || wecom.sent[0].to != "u@example.com" {
		t.Fatalf("expected one WeCom delivery, got %+v", wecom.sent)
	}
	if len(smtp.sent) != 0 || len(smtp.cfgs) != 0 {
		t.Fatalf("the SMTP sender must not be touched on the wecom transport: %+v", smtp.cfgs)
	}
	if wecom.cfgs[0].CorpID != "ww123" || wecom.cfgs[0].AgentSecret != "wecom-secret" {
		t.Fatalf("config not resolved: %+v", wecom.cfgs[0])
	}
	status := svc.Status()
	if !status.Configured || status.SentTotal != 1 {
		t.Fatalf("status: %+v", status)
	}
}

func TestDefaultTransportStaysSMTP(t *testing.T) {
	settings := configuredSettings()
	svc, smtp, wecom := newWeComTestService(settings)
	// newWeComTestService wires both fakes; the default transport must
	// pick SMTP even with wecom credentials absent.
	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(smtp.sent) != 1 || len(wecom.sent) != 0 {
		t.Fatalf("default transport must be smtp: smtp=%d wecom=%d", len(smtp.sent), len(wecom.sent))
	}
}

func TestWeComTransportRequiresCredentials(t *testing.T) {
	settings := wecomSettings()
	delete(settings.strs, "mail.wecom.corp_id")
	svc, _, wecom := newWeComTestService(settings)

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err == nil || classify(err) != mailer.CategoryConfig {
		t.Fatalf("missing corp id must be a config failure, got %v", err)
	}
	if len(wecom.sent) != 0 {
		t.Fatalf("nothing may be sent: %+v", wecom.sent)
	}
}

func TestUnknownTransportIsConfigFailure(t *testing.T) {
	settings := configuredSettings()
	settings.strs["mail.transport"] = "carrier-pigeon"
	svc, _, _ := newWeComTestService(settings)

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err == nil || classify(err) != mailer.CategoryConfig {
		t.Fatalf("unknown transport must be a config failure, got %v", err)
	}
}

func TestWeComTransportDecryptsStoredSecret(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "6162636465666768696a6b6c6d6e6f706162636465666768696a6b6c6d6e6f70")
	cipher, err := utils.EncryptAESGCM("wecom-secret", utils.GetAESKey())
	if err != nil {
		t.Fatal(err)
	}
	settings := wecomSettings()
	settings.strs["mail.wecom.agent_secret"] = cipher
	svc, _, wecom := newWeComTestService(settings)

	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := wecom.cfgs[0].AgentSecret; got != "wecom-secret" {
		t.Fatalf("config must decrypt the stored secret, got %q", got)
	}
}

func TestWeComFailureScrubsSecretAndRecipient(t *testing.T) {
	svc, _, wecom := newWeComTestService(wecomSettings())
	// A hostile reply echoing the app secret and the recipient must be
	// scrubbed before the error reaches the admin UI or failure logs.
	wecom.err = &mailer.SendError{
		Category: mailer.CategoryAuth,
		Err:      errors.New("40001 rejected secret wecom-secret for u@example.com"),
	}

	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	if err == nil {
		t.Fatal("expected a delivery error")
	}
	if got := classify(err); got != mailer.CategoryAuth {
		t.Fatalf("category: %q", got)
	}
	if strings.Contains(err.Error(), "wecom-secret") {
		t.Fatalf("error must never contain the app secret: %s", err.Error())
	}
	if strings.Contains(err.Error(), "u@example.com") {
		t.Fatalf("error must never contain the raw recipient: %s", err.Error())
	}
}

func TestSendTestNamesTheTransportChannel(t *testing.T) {
	svc, _, wecom := newWeComTestService(wecomSettings())
	if err := svc.SendTest(context.Background(), "ops@example.com"); err != nil {
		t.Fatalf("send test: %v", err)
	}
	if len(wecom.sent) != 1 {
		t.Fatalf("expected one delivery, got %+v", wecom.sent)
	}
	if !strings.Contains(wecom.sent[0].body, "企业微信") {
		t.Fatalf("the test body must name the wecom channel: %q", wecom.sent[0].body)
	}
	if strings.Contains(wecom.sent[0].body, "SMTP") {
		t.Fatalf("the wecom test body must not mention SMTP: %q", wecom.sent[0].body)
	}
}

func TestTransportValueIsNormalized(t *testing.T) {
	settings := wecomSettings()
	settings.strs["mail.transport"] = " WeCom "
	svc, smtp, wecom := newWeComTestService(settings)
	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(wecom.sent) != 1 || len(smtp.sent) != 0 {
		t.Fatalf("transport must be case/space-insensitive: smtp=%d wecom=%d", len(smtp.sent), len(wecom.sent))
	}
}

// A failure the queue cannot heal by repeating must skip asynq's retry
// budget and archive immediately (the payload stays resendable by hand);
// a transient failure keeps the normal retry schedule.
func TestHandleSendSkipsRetryForPermanentErrors(t *testing.T) {
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)
	payload, err := json.Marshal(interfaces.MailMessage{To: "u@example.com", Template: mailer.TemplateTest})
	if err != nil {
		t.Fatal(err)
	}

	sender.err = &mailer.SendError{
		Category:  mailer.CategoryProtocol,
		Permanent: true,
		Err:       errors.New("550 mailbox unavailable"),
	}
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, payload))
	if err == nil || !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("a permanent delivery error must skip retry, got %v", err)
	}

	sender.err = &mailer.SendError{
		Category: mailer.CategoryConnect,
		Err:      errors.New("connection refused"),
	}
	err = svc.HandleSend(context.Background(), asynq.NewTask(types.TypeMailSend, payload))
	if err == nil || errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("a transient delivery error must stay retryable, got %v", err)
	}
}

// scrubSendError rebuilds the classified error; the permanent flag is part
// of that contract and must survive the scrub (the credential may appear in
// the same hostile reply).
func TestScrubSendErrorPreservesPermanent(t *testing.T) {
	settings := configuredSettings()
	settings.strs["mail.smtp.password"] = "hunter2-secret"
	svc, sender, _ := newTestService(settings)
	sender.err = &mailer.SendError{
		Category:  mailer.CategoryAuth,
		Permanent: true,
		Err:       errors.New("535 rejected password hunter2-secret for u@example.com"),
	}
	err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplateTest,
	})
	var sendErr *mailer.SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("expected a SendError, got %v", err)
	}
	if !sendErr.Permanent {
		t.Fatal("scrubbing must preserve the permanent flag")
	}
	if strings.Contains(err.Error(), "hunter2-secret") {
		t.Fatal("error must never contain the SMTP password")
	}
}

// An operator-triggered test mail must be visibly marked so the recipient
// cannot mistake it for a real transactional message.
func TestSendNowMarksTestMailSubject(t *testing.T) {
	settings := configuredSettings()
	svc, sender, _ := newTestService(settings)
	vars := map[string]string{
		"ResetURL":       "https://nora.example.com/reset-password?token=t",
		"ExpiresMinutes": "30",
	}
	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "u@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh", Vars: vars, Test: true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || !strings.HasPrefix(sender.sent[0].subject, "[TEST] ") {
		t.Fatalf("test mail must carry the subject marker, got %+v", sender.sent)
	}
	// A normal message keeps its subject untouched.
	if err := svc.SendNow(context.Background(), interfaces.MailMessage{
		To: "v@example.com", Template: mailer.TemplatePasswordReset, Locale: "zh", Vars: vars,
	}); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 2 || strings.HasPrefix(sender.sent[1].subject, "[TEST] ") {
		t.Fatalf("a normal mail must not be marked, got %+v", sender.sent)
	}
}

func TestConfiguredRequiresEnabledAndValidSMTPConfig(t *testing.T) {
	ctx := context.Background()
	settings := configuredSettings()
	svc, _, _ := newTestService(settings)

	if !svc.Configured(ctx) {
		t.Fatal("a complete, enabled SMTP configuration must report usable")
	}
	settings.bools["mail.enabled"] = false
	if svc.Configured(ctx) {
		t.Fatal("mail disabled by the switch must report unusable")
	}
	settings.bools["mail.enabled"] = true
	delete(settings.strs, "mail.smtp.from")
	if svc.Configured(ctx) {
		t.Fatal("a missing sender address must count as unusable")
	}
	settings.strs["mail.smtp.from"] = "bot@example.com"
	settings.strs["mail.transport"] = "carrier-pigeon"
	if svc.Configured(ctx) {
		t.Fatal("an unknown transport must count as unusable")
	}
	settings.strs["mail.transport"] = "smtp"
	settings.ints["mail.smtp.port"] = 70000
	if svc.Configured(ctx) {
		t.Fatal("an out-of-range port must count as unusable")
	}
}

func TestConfiguredWeComTransportRequiresCredentials(t *testing.T) {
	ctx := context.Background()
	settings := &fakeSettings{
		strs: map[string]string{
			"mail.transport":          "wecom",
			"mail.wecom.corp_id":      "corp",
			"mail.wecom.agent_secret": "secret",
		},
		ints:  map[string]int64{"mail.wecom.timeout_seconds": 15},
		bools: map[string]bool{"mail.enabled": true},
	}
	svc, _, _ := newTestService(settings)

	if !svc.Configured(ctx) {
		t.Fatal("a complete, enabled WeCom configuration must report usable")
	}
	delete(settings.strs, "mail.wecom.agent_secret")
	if svc.Configured(ctx) {
		t.Fatal("a missing WeCom secret must count as unusable")
	}
}

func TestConfiguredRejectsUndecryptablePassword(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "not-a-valid-32-byte-key")
	settings := configuredSettings()
	settings.strs["mail.smtp.password"] = "enc:v1:not-decryptable"
	svc, _, _ := newTestService(settings)

	if svc.Configured(context.Background()) {
		t.Fatal("a stored credential that cannot be decrypted must count as unusable")
	}
}
