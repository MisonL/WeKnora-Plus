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
	"net/mail"
	"sort"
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
	// rateWindow is the fixed window for the per-domain send cap: each
	// domain's window starts at its first send and resets an hour later.
	rateWindow = time.Hour
	// domainWindowCap bounds the per-domain limiter map so a flood of
	// distinct recipient domains cannot grow it without limit.
	domainWindowCap = 4096
)

// Outbound transport identifiers (mail.transport).
const (
	TransportSMTP  = "smtp"
	TransportWeCom = "wecom"
)

// sender abstracts mailer.Sender for tests.
type sender interface {
	Send(ctx context.Context, cfg mailer.Config, msg mailer.Message) error
}

// wecomSender abstracts mailer.WeComSender for tests.
type wecomSender interface {
	Send(ctx context.Context, cfg mailer.WeComConfig, msg mailer.Message) error
}

// enqueueContexter is the optional context-aware form implemented by
// *asynq.Client. Using it forwards the caller's deadline into the Redis
// round-trip instead of letting the client run on context.Background();
// the synchronous Lite enqueuer does not implement it.
type enqueueContexter interface {
	EnqueueContext(ctx context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// Service implements interfaces.MailService.
type Service struct {
	settings interfaces.SystemSettingService
	enqueuer interfaces.TaskEnqueuer
	sender   sender
	wecom    wecomSender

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
		wecom:    &mailer.WeComSender{},
		limits:   make(map[string]*domainWindow),
		now:      time.Now,
	}
}

func (s *Service) enabled(ctx context.Context) bool {
	return s.settings.GetBool(ctx, "mail.enabled", "WEKNORA_MAIL_ENABLED", false)
}

// Configured reports whether outbound mail can be delivered right now:
// the enabled switch is on and the selected transport resolves to a valid
// configuration (including decryptable credentials).
func (s *Service) Configured(ctx context.Context) bool {
	if s == nil || s.settings == nil || !s.enabled(ctx) {
		return false
	}
	switch s.transport(ctx) {
	case TransportSMTP:
		cfg, err := s.config(ctx)
		return err == nil && cfg.Validate() == nil
	case TransportWeCom:
		cfg, err := s.wecomConfig(ctx)
		return err == nil && cfg.Validate() == nil
	default:
		return false
	}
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

// transport resolves the configured outbound channel. Unknown values are
// returned verbatim so deliver can fail closed with a config error instead
// of silently falling back to a transport the operator did not choose.
func (s *Service) transport(ctx context.Context) string {
	return strings.ToLower(strings.TrimSpace(
		s.settings.GetString(ctx, "mail.transport", "WEKNORA_MAIL_TRANSPORT", TransportSMTP)))
}

// wecomConfig resolves the 企业微信邮件 settings. The app secret is
// decrypted here and only lives in memory for the duration of a send.
func (s *Service) wecomConfig(ctx context.Context) (mailer.WeComConfig, error) {
	secret := s.settings.GetString(ctx, "mail.wecom.agent_secret", "WEKNORA_WECOM_AGENT_SECRET", "")
	if secret != "" {
		plain, err := utils.DecryptStoredSecret(secret)
		if err != nil {
			return mailer.WeComConfig{}, fmt.Errorf(
				"WeCom app secret cannot be decrypted; check SYSTEM_AES_KEY: %w", err)
		}
		secret = plain
	}
	timeout := s.settings.GetInt(ctx, "mail.wecom.timeout_seconds", "WEKNORA_WECOM_TIMEOUT_SECONDS", 15)
	return mailer.WeComConfig{
		CorpID:      strings.TrimSpace(s.settings.GetString(ctx, "mail.wecom.corp_id", "WEKNORA_WECOM_CORP_ID", "")),
		AgentSecret: secret,
		Timeout:     time.Duration(timeout) * time.Second,
	}, nil
}

// SendTest delivers the test template synchronously. It bypasses the
// enabled switch and the rate limiter by design.
func (s *Service) SendTest(ctx context.Context, to string) error {
	channel := "SMTP"
	if s.transport(ctx) == TransportWeCom {
		channel = "企业微信应用邮箱"
	}
	vars := map[string]string{
		"SentAt":  s.now().Format("2006-01-02 15:04:05 MST"),
		"Channel": channel,
	}
	locale := s.settings.GetString(ctx, "mail.locale", "WEKNORA_MAIL_LOCALE", "zh")
	subject, body, err := mailer.Render(mailer.TemplateTest, locale, vars)
	if err != nil {
		return err
	}
	return s.deliver(ctx, to, subject, body, vars, false)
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
	return s.deliver(ctx, msg.To, testMarkedSubject(subject, msg.Test), body, msg.Vars, true)
}

// EnqueueAsync schedules a delivery. The rendered content is intentionally
// produced inside the handler so a config or template fix applies to
// queued mail as well.
func (s *Service) EnqueueAsync(ctx context.Context, msg interfaces.MailMessage) error {
	if !s.enabled(ctx) {
		logger.Infof(ctx, "[mail] disabled; not enqueueing %q to %s", msg.Template, maskAddress(msg.To))
		return nil
	}
	if s.enqueuer == nil {
		// No queue wired (tests, degenerate deployments): send inline.
		// No payload reaches shared storage, so sealing is unnecessary —
		// and must not require a key the deployment may not have.
		return s.SendNow(ctx, msg)
	}
	if msg.SealVars && len(msg.Vars) > 0 {
		sealed, err := sealMailEnvelope(msg)
		if err != nil {
			// Fail closed: enqueueing the plaintext would put a live bearer
			// link into the queue, which is exactly what sealing prevents.
			return fmt.Errorf("seal mail task: %w", err)
		}
		msg.SealedVars = sealed
		msg.Vars = nil
	}
	msg.SealVars = false
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode mail task: %w", err)
	}
	task := asynq.NewTask(types.TypeMailSend, payload)
	opts := []asynq.Option{asynq.Queue(types.QueueSync), asynq.MaxRetry(maxRetry), asynq.Timeout(taskTimeout)}
	var enqueueErr error
	if ec, ok := s.enqueuer.(enqueueContexter); ok {
		_, enqueueErr = ec.EnqueueContext(ctx, task, opts...)
	} else {
		_, enqueueErr = s.enqueuer.Enqueue(task, opts...)
	}
	if enqueueErr != nil {
		return fmt.Errorf("enqueue mail task: %w", enqueueErr)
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
	if msg.SealedVars != "" {
		env, err := unsealMailEnvelope(msg.SealedVars)
		if err != nil {
			if errors.Is(err, errMailEnvelopeShape) {
				// No amount of retrying turns an unrecognized payload into
				// an envelope; archive it for an operator to resend.
				return fmt.Errorf("%w: %v", asynq.SkipRetry, err)
			}
			// Retryable on purpose: a rotated or missing key can be
			// repaired within the retry window, and the row is already
			// ciphertext so nothing leaks while it waits.
			return fmt.Errorf("unseal mail task: %w", err)
		}
		// The recipient and template are authenticated inside the
		// envelope; a queue writer who swaps either field is caught here.
		if env.To != msg.To || env.Template != msg.Template {
			return fmt.Errorf("%w: sealed envelope does not match task metadata", asynq.SkipRetry)
		}
		msg.Vars = env.Vars
	}
	// Only bad payloads are permanent: an invalid recipient, an unknown
	// template or missing required variables can never be fixed by
	// retrying. Everything else — SMTP misconfiguration, an undecryptable
	// password after a key rotation — stays retryable so an operator has
	// the retry window to repair the deployment before the dead letter.
	if err := mailer.ValidateRecipient(msg.To); err != nil {
		return fmt.Errorf("%w: %v", asynq.SkipRetry, err)
	}
	subject, body, err := mailer.Render(msg.Template, msg.Locale, msg.Vars)
	if err != nil {
		return fmt.Errorf("%w: %v", asynq.SkipRetry, err)
	}
	return queueError(s.deliver(ctx, msg.To, testMarkedSubject(subject, msg.Test), body, msg.Vars, true))
}

// queueError marks errors the queue cannot heal by repeating as permanent
// (asynq.SkipRetry). The payload lands in the dead-letter table intact and
// an operator resends it after the repair, instead of the task burning its
// retry budget on a failure that cannot change.
// testMarkedSubject prefixes operator-triggered test mail so the recipient
// cannot mistake it for a real transactional message.
func testMarkedSubject(subject string, test bool) string {
	if !test {
		return subject
	}
	return "[TEST] " + subject
}

func queueError(err error) error {
	if err == nil {
		return nil
	}
	var sendErr *mailer.SendError
	if errors.As(err, &sendErr) && sendErr.Permanent {
		return fmt.Errorf("%w: %v", asynq.SkipRetry, err)
	}
	return err
}

// deliver performs the send and records the outcome. enforceLimit controls
// the per-domain cap (test sends bypass it). vars are the template
// variables whose values must never surface on the error chain.
func (s *Service) deliver(
	ctx context.Context, to, subject, body string, vars map[string]string, enforceLimit bool,
) error {
	var (
		send    func(context.Context) error
		secrets []string
	)
	switch transport := s.transport(ctx); transport {
	case TransportSMTP:
		cfg, err := s.config(ctx)
		if err != nil {
			return s.deliveryConfigFailure(err)
		}
		// Validate the full config before the limiter consumes quota: a
		// missing host/from is repairable, and after the repair the same
		// domain should not already be rate-limited by failed attempts.
		if err := cfg.Validate(); err != nil {
			return s.deliveryConfigFailure(err)
		}
		secrets = []string{cfg.Password}
		send = func(ctx context.Context) error {
			return s.sender.Send(ctx, cfg, mailer.Message{To: to, Subject: subject, Body: body})
		}
	case TransportWeCom:
		cfg, err := s.wecomConfig(ctx)
		if err != nil {
			return s.deliveryConfigFailure(err)
		}
		if err := cfg.Validate(); err != nil {
			return s.deliveryConfigFailure(err)
		}
		secrets = []string{cfg.AgentSecret}
		send = func(ctx context.Context) error {
			return s.wecom.Send(ctx, cfg, mailer.Message{To: to, Subject: subject, Body: body})
		}
	default:
		// An unknown transport must never fall back to another channel the
		// operator did not choose.
		return s.deliveryConfigFailure(fmt.Errorf("unknown mail transport %q", transport))
	}
	if err := mailer.ValidateRecipient(to); err != nil {
		// Checked before the limiter so repeated bad addresses cannot burn
		// a valid domain's hourly quota.
		return s.deliveryConfigFailure(err)
	}
	if enforceLimit {
		if err := s.checkRateLimit(ctx, to); err != nil {
			s.recordFailure(err)
			return err
		}
	}
	err := send(ctx)
	if err != nil {
		// Defence in depth: the credentials and the raw recipient must not
		// ride along on the error chain that asynq persists (dead-letter,
		// failure logs, admin test responses).
		err = scrubSendError(err, to, secrets, vars)
		s.recordFailure(err)
		logger.Errorf(ctx, "[mail] delivery to %s failed: %s", maskAddress(to), classify(err))
		return err
	}
	s.recordSuccess()
	logger.Infof(ctx, "[mail] delivered to %s", maskAddress(to))
	return nil
}

// deliveryConfigFailure wraps an unresolvable or invalid configuration as
// a config-category failure so the admin UI surfaces "config" instead of a
// bare "error", records it, and returns it.
func (s *Service) deliveryConfigFailure(err error) error {
	err = &mailer.SendError{Category: mailer.CategoryConfig, Err: err}
	s.recordFailure(err)
	return err
}

// scrubSendError masks the transport credentials (the SMTP password or
// the WeCom app secret) and the recipient address in a delivery error
// while preserving the *mailer.SendError category, so callers keep the
// classified shape and everything downstream (dead letter, Lite failure
// log, admin response) sees scrubbed text only.
func scrubSendError(err error, to string, secrets []string, vars map[string]string) error {
	// The recipient may be given as a display-name form while a verbose
	// relay echoes only the bare address (or vice versa); scrub both.
	maskedTo := maskAddress(to)
	bareTo := ""
	if parsed, err := mail.ParseAddress(to); err == nil {
		bareTo = parsed.Address
		maskedTo = maskAddress(bareTo)
	}
	// Collect every occurrence interval first and mask the merged spans in
	// one pass. Sequential in-place replacements would be order-dependent:
	// when one secret value contains another ("Alice" inside "Alice 合同归档"),
	// masking the short value first breaks the longer value's match and
	// leaves its remainder in the persisted text.
	type maskSpan struct {
		start, end int
		repl       string
	}
	scrub := func(text string) string {
		var spans []maskSpan
		addSpans := func(needle, repl string) {
			if needle == "" {
				return
			}
			for from := 0; from < len(text); {
				i := strings.Index(text[from:], needle)
				if i < 0 {
					return
				}
				start := from + i
				spans = append(spans, maskSpan{start: start, end: start + len(needle), repl: repl})
				// Advance by one byte, not the needle length: self-overlapping
				// occurrences (e.g. "abab" in "ababab") must all be covered.
				from = start + 1
			}
		}
		for _, secret := range secrets {
			addSpans(secret, "***")
		}
		addSpans(to, maskedTo)
		if bareTo != "" && bareTo != to {
			addSpans(bareTo, maskedTo)
		}
		// A relay that echoes the message body in its reply must not leak
		// the template variables (tenant/inviter names now; reset links and
		// codes once those flows are wired) into logs or dead letters.
		for _, v := range vars {
			if len(v) >= 2 {
				addSpans(v, "***")
			}
		}
		if len(spans) == 0 {
			return text
		}
		sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
		var b strings.Builder
		prev := 0
		for i := 0; i < len(spans); {
			cur := spans[i]
			j := i + 1
			// Strictly overlapping, not touching: an address that starts
			// exactly where a masked name ends keeps its own mask.
			for j < len(spans) && spans[j].start < cur.end {
				if spans[j].end > cur.end {
					cur.end = spans[j].end
				}
				// Overlapping spans of different classes collapse to the
				// safest marker rather than one class winning arbitrarily.
				if spans[j].repl != cur.repl {
					cur.repl = "***"
				}
				j++
			}
			b.WriteString(text[prev:cur.start])
			b.WriteString(cur.repl)
			prev = cur.end
			i = j
		}
		b.WriteString(text[prev:])
		return b.String()
	}
	var sendErr *mailer.SendError
	if errors.As(err, &sendErr) {
		inner := ""
		if sendErr.Err != nil {
			inner = sendErr.Err.Error()
		}
		if scrubbed := scrub(inner); scrubbed != inner {
			return &mailer.SendError{
				Category:  sendErr.Category,
				Permanent: sendErr.Permanent,
				Err:       errors.New(scrubbed),
			}
		}
		return err
	}
	if scrubbed := scrub(err.Error()); scrubbed != err.Error() {
		return errors.New(scrubbed)
	}
	return err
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
	if len(s.limits) >= domainWindowCap {
		for d, w := range s.limits {
			if now.Sub(w.start) >= rateWindow {
				delete(s.limits, d)
			}
		}
		if _, known := s.limits[domain]; !known && len(s.limits) >= domainWindowCap {
			return &mailer.SendError{
				Category: mailer.CategoryRateLimited,
				Err:      errors.New("too many distinct recipient domains in the rate window"),
			}
		}
	}
	window, ok := s.limits[domain]
	if !ok || now.Sub(window.start) >= rateWindow {
		window = &domainWindow{start: now}
		s.limits[domain] = window
	}
	if int64(window.count) >= limit {
		return &mailer.SendError{
			Category: mailer.CategoryRateLimited,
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
	configured := false
	switch s.transport(ctx) {
	case TransportSMTP:
		if cfg, err := s.config(ctx); err == nil {
			configured = cfg.Host != "" && cfg.From != ""
		}
	case TransportWeCom:
		if cfg, err := s.wecomConfig(ctx); err == nil {
			configured = cfg.CorpID != "" && cfg.AgentSecret != ""
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	status.Enabled = enabled
	status.Configured = configured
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
	// A display-name form would otherwise mask the name and leave the
	// domain mangled; normalize first, as the scrubbing does.
	if parsed, err := mail.ParseAddress(addr); err == nil {
		addr = parsed.Address
	}
	at := strings.LastIndex(addr, "@")
	if at <= 0 {
		return "***"
	}
	return addr[:1] + "***" + addr[at:]
}

// addressDomain extracts the normalized domain used as the rate-limit key.
// Display-name forms ("Ops" <ops@corp.com>) must collapse onto the bare
// address, or one real domain could be spelled many ways to bypass the cap.
func addressDomain(addr string) string {
	if parsed, err := mail.ParseAddress(addr); err == nil {
		addr = parsed.Address
	}
	at := strings.LastIndex(addr, "@")
	if at < 0 || at == len(addr)-1 {
		return ""
	}
	return strings.ToLower(addr[at+1:])
}
