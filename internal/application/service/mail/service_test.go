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
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentMail{to: msg.To, subject: msg.Subject, body: msg.Body})
	return nil
}

type fakeEnqueuer struct {
	tasks []*asynq.Task
}

func (f *fakeEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	f.tasks = append(f.tasks, task)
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
	sender.err = &mailer.SendError{Category: mailer.CategoryAuth, Err: errors.New("535 credentials rejected")}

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
	status := svc.Status()
	if status.FailedTotal != 1 || status.LastError != mailer.CategoryAuth {
		t.Fatalf("status: %+v", status)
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
