// Package mail renders and delivers outbound email on top of the mailer
// infrastructure. Configuration lives in the system settings registry
// (mail.*), so operators tune it from the management UI; the password is
// stored encrypted with SYSTEM_AES_KEY.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hibiken/asynq"

	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	// taskTimeout bounds one asynchronous delivery attempt end to end.
	taskTimeout = 2 * time.Minute
	// maxRetry matches other best-effort maintenance tasks.
	maxRetry = 5
	// rateWindow is the sliding window for the per-domain send cap.
	rateWindow = time.Hour
)

// sender abstracts mailer.Sender for tests.
type sender interface {
	Send(ctx context.Context, cfg mailer.Config, msg mailer.Message) error
}

// Service implements interfaces.MailService.
type Service struct {
	settings interfaces.SystemSettingService
	enqueuer interfaces.TaskEnqueuer
	sender   sender

	mu     sync.Mutex
	status interfaces.MailStatus
	// limits counts deliveries per recipient domain inside the current
	// window. In-memory by design: each replica enforces its own share,
	// which is enough to stop a misbehaving caller from turning the
	// deployment into an open relay.
	limits map[string]*domainWindow
	now    func() time.Time
}

type domainWindow struct {
	start time.Time
	count int
}

// NewService constructs the mail service. The enqueuer may be nil in
// contexts without a task queue (tests); EnqueueAsync then falls back to a
// synchronous send.
func NewService(settings interfaces.SystemSettingService, enqueuer interfaces.TaskEnqueuer) *Service {
	return &Service{
		settings: settings,
		enqueuer: enqueuer,
		sender:   &mailer.Sender{},
		limits:   make(map[string]*domainWindow),
		now:      time.Now,
	}
}

func (s *Service) enabled(ctx context.Context) bool {
	return s.settings.GetBool(ctx, "mail.enabled", "WEKNORA_MAIL_ENABLED", false)
}

// config resolves the SMTP settings (DB > ENV > default) into a mailer
// config. The password is decrypted here and only lives in memory for the
// duration of a send.
func (s *Service) config(ctx context.Context) (mailer.Config, error) {
	password := s.settings.GetString(ctx, "mail.smtp.password", "WEKNORA_SMTP_PASSWORD", "")
	if password != "" {
		plain, err := utils.DecryptStoredSecret(password)
		if err != nil {
			return mailer.Config{}, fmt.Errorf(
				"SMTP password cannot be decrypted; check SYSTEM_AES_KEY: %w", err)
		}
		password = plain
	}
	timeout := s.settings.GetInt(ctx, "mail.smtp.timeout_seconds", "WEKNORA_SMTP_TIMEOUT_SECONDS", 15)
	return mailer.Config{
		Host: strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.host", "WEKNORA_SMTP_HOST", "")),
		Port: int(s.settings.GetInt(ctx, "mail.smtp.port", "WEKNORA_SMTP_PORT", 587)),
		Security: strings.ToLower(strings.TrimSpace(
			s.settings.GetString(ctx, "mail.smtp.security", "WEKNORA_SMTP_SECURITY", mailer.SecuritySTARTTLS))),
		Username: strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.username", "WEKNORA_SMTP_USERNAME", "")),
		Password: password,
		From:     strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.from", "WEKNORA_SMTP_FROM", "")),
		FromName: strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.from_name", "WEKNORA_SMTP_FROM_NAME", "")),
		Timeout:  time.Duration(timeout) * time.Second,
	}, nil
}

// SendTest delivers the test template synchronously. It bypasses the
// enabled switch and the rate limiter by design.
func (s *Service) SendTest(ctx context.Context, to string) error {
	subject, body, err := mailer.Render(mailer.TemplateTest, "zh", map[string]string{
		"SentAt": s.now().Format("2006-01-02 15:04:05 MST"),
	})
	if err != nil {
		return err
	}
	return s.deliver(ctx, to, subject, body, false)
}

// SendNow delivers synchronously, honouring the enabled switch and the
// per-domain rate limit.
func (s *Service) SendNow(ctx context.Context, msg interfaces.MailMessage) error {
	if !s.enabled(ctx) {
		logger.Infof(ctx, "[mail] disabled; skipping %q to %s", msg.Template, maskAddress(msg.To))
		return nil
	}
	subject, body, err := mailer.Render(msg.Template, msg.Locale, msg.Vars)
	if err != nil {
		return err
	}
	return s.deliver(ctx, msg.To, subject, body, true)
}

// EnqueueAsync schedules a delivery. The rendered content is intentionally
// produced inside the handler so a config or template fix applies to
// queued mail as well.
func (s *Service) EnqueueAsync(ctx context.Context, msg interfaces.MailMessage) error {
	if !s.enabled(ctx) {
		logger.Infof(ctx, "[mail] disabled; not enqueueing %q to %s", msg.Template, maskAddress(msg.To))
		return nil
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode mail task: %w", err)
	}
	if s.enqueuer == nil {
		// No queue wired (tests, degenerate deployments): send inline.
		return s.SendNow(ctx, msg)
	}
	task := asynq.NewTask(types.TypeMailSend, payload)
	if _, err := s.enqueuer.Enqueue(task,
		asynq.Queue(types.QueueSync), asynq.MaxRetry(maxRetry), asynq.Timeout(taskTimeout)); err != nil {
		return fmt.Errorf("enqueue mail task: %w", err)
	}
	return nil
}

// HandleSend is the asynchronous delivery handler.
func (s *Service) HandleSend(ctx context.Context, task *asynq.Task) error {
	var msg interfaces.MailMessage
	if err := json.Unmarshal(task.Payload(), &msg); err != nil {
		return fmt.Errorf("%w: decode mail payload: %v", asynq.SkipRetry, err)
	}
	if !s.enabled(ctx) {
		logger.Infof(ctx, "[mail] disabled; dropping queued %q to %s", msg.Template, maskAddress(msg.To))
		return nil
	}
	subject, body, err := mailer.Render(msg.Template, msg.Locale, msg.Vars)
	if err != nil {
		// Unknown template or malformed catalog: retrying cannot help.
		return fmt.Errorf("%w: %v", asynq.SkipRetry, err)
	}
	return s.deliver(ctx, msg.To, subject, body, true)
}

// deliver performs the send and records the outcome. enforceLimit controls
// the per-domain cap (test sends bypass it).
func (s *Service) deliver(ctx context.Context, to, subject, body string, enforceLimit bool) error {
	cfg, err := s.config(ctx)
	if err != nil {
		s.recordFailure(err)
		return err
	}
	if enforceLimit {
		if err := s.checkRateLimit(ctx, to); err != nil {
			s.recordFailure(err)
			return err
		}
	}
	err = s.sender.Send(ctx, cfg, mailer.Message{To: to, Subject: subject, Body: body})
	if err != nil {
		// Defence in depth: no error path may echo the SMTP password.
		if cfg.Password != "" && strings.Contains(err.Error(), cfg.Password) {
			err = errors.New(strings.ReplaceAll(err.Error(), cfg.Password, "***"))
		}
		s.recordFailure(err)
		logger.Errorf(ctx, "[mail] delivery to %s failed: %s", maskAddress(to), classify(err))
		return err
	}
	s.recordSuccess()
	logger.Infof(ctx, "[mail] delivered to %s", maskAddress(to))
	return nil
}

// checkRateLimit enforces mail.rate_limit_per_domain_hour.
func (s *Service) checkRateLimit(ctx context.Context, to string) error {
	domain := addressDomain(to)
	if domain == "" {
		return nil
	}
	limit := s.settings.GetInt(ctx, "mail.rate_limit_per_domain_hour", "WEKNORA_MAIL_RATE_LIMIT_PER_DOMAIN_HOUR", 60)
	if limit <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	window, ok := s.limits[domain]
	if !ok || now.Sub(window.start) >= rateWindow {
		window = &domainWindow{start: now}
		s.limits[domain] = window
	}
	if int64(window.count) >= limit {
		return &mailer.SendError{
			Category: "rate_limited",
			Err:      fmt.Errorf("per-domain hourly send limit reached for %q", domain),
		}
	}
	window.count++
	return nil
}

func (s *Service) recordSuccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.SentTotal++
	s.status.LastSuccessAt = s.now().Format(time.RFC3339)
}

func (s *Service) recordFailure(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.FailedTotal++
	s.status.LastFailureAt = s.now().Format(time.RFC3339)
	s.status.LastError = classify(err)
}

// Status reports the latest delivery state.
func (s *Service) Status() interfaces.MailStatus {
	ctx := context.Background()
	enabled := s.enabled(ctx)
	cfg, err := s.config(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	status.Enabled = enabled
	status.Configured = err == nil && cfg.Host != "" && cfg.From != ""
	return status
}

// classify extracts the failure category, defaulting to "error".
func classify(err error) string {
	var sendErr *mailer.SendError
	if errors.As(err, &sendErr) {
		return sendErr.Category
	}
	return "error"
}

// maskAddress keeps the domain and first character for log correlation
// without persisting a full recipient address.
func maskAddress(addr string) string {
	at := strings.LastIndex(addr, "@")
	if at <= 0 {
		return "***"
	}
	return addr[:1] + "***" + addr[at:]
}

func addressDomain(addr string) string {
	at := strings.LastIndex(addr, "@")
	if at < 0 || at == len(addr)-1 {
		return ""
	}
	return strings.ToLower(addr[at+1:])
}
