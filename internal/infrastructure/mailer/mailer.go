// Package mailer sends outbound email through an operator-configured SMTP
// endpoint. It speaks the three deployment shapes the settings expose:
// implicit TLS (ssl), STARTTLS upgrade, and plaintext (trusted internal
// relays only). The package is deliberately dependency-free beyond the
// standard library: the app parses untrusted uploads in-process, and the
// outgoing path should not widen the dependency surface.
package mailer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Security modes accepted by Config.Security.
const (
	SecuritySTARTTLS = "starttls"
	SecuritySSL      = "ssl"
	SecurityPlain    = "plain"
)

// Failure categories. Callers surface these to operators verbatim (the
// management UI maps them to localized hints) and use them for metrics.
const (
	CategoryConfig   = "config"
	CategoryConnect  = "connect"
	CategoryTLS      = "tls"
	CategoryAuth     = "auth"
	CategoryProtocol = "protocol"
	CategoryTimeout  = "timeout"
)

// Config is one SMTP endpoint description resolved from system settings.
type Config struct {
	Host     string
	Port     int
	Security string // ssl | starttls | plain
	Username string
	Password string
	From     string
	FromName string
	Timeout  time.Duration
}

// Validate rejects configurations that cannot possibly send. The error
// text is operator-facing: it names the field, never the values.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return errors.New("SMTP host is not configured")
	}
	if strings.ContainsAny(c.Host, " \t\r\n") {
		return errors.New("SMTP host contains whitespace")
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("SMTP port %d is out of range", c.Port)
	}
	switch c.Security {
	case SecuritySTARTTLS, SecuritySSL, SecurityPlain:
	default:
		return fmt.Errorf("unknown SMTP security mode %q", c.Security)
	}
	if err := validateAddress("sender address", c.From); err != nil {
		return err
	}
	if strings.ContainsAny(c.FromName, "\r\n") {
		return errors.New("sender name must not contain line breaks")
	}
	if c.Timeout <= 0 {
		return errors.New("SMTP timeout must be positive")
	}
	return nil
}

func validateAddress(label, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is not configured", label)
	}
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("%s must not contain line breaks", label)
	}
	if _, err := mail.ParseAddress(value); err != nil {
		return fmt.Errorf("%s is not a valid email address", label)
	}
	return nil
}

// ValidateRecipient reports whether addr is a single RFC 5322 address that
// is safe to put in an envelope. Callers validate before enqueueing or
// rate-limiting so an invalid address is a permanent payload error rather
// than a retried delivery.
func ValidateRecipient(addr string) error {
	return validateAddress("recipient address", addr)
}

// Message is one rendered outbound email. Body is plain text; the mailer
// never emits HTML, so downstream email clients cannot be fed markup from
// user-controlled template variables.
type Message struct {
	To      string
	Subject string
	Body    string
}

// SendError carries the failure category so handlers can distinguish
// connect / tls / auth / protocol / timeout without string matching.
// Permanent marks failures that an identical retry cannot heal (an SMTP
// 5xx rejection, an upstream 4xx answering the same payload); the queue
// skips its retry budget for those and archives the payload for manual
// resend. Everything else keeps the normal retry schedule.
type SendError struct {
	Category  string
	Permanent bool
	Err       error
}

func (e *SendError) Error() string {
	if e.Err == nil {
		return e.Category + " error"
	}
	return e.Category + ": " + e.Err.Error()
}

func (e *SendError) Unwrap() error { return e.Err }

func sendErr(category string, err error) error {
	if err == nil {
		return nil
	}
	if isTimeout(err) {
		category = CategoryTimeout
	}
	return &SendError{Category: category, Err: err}
}

// smtpReply classifies a failure that carries an SMTP reply code. 4xx
// replies are transient (greylisting, mailbox busy) and stay retryable;
// 5xx replies reject the sender, the recipient or the message permanently,
// so the queue must not spend its retry budget on them.
func smtpReply(category string, err error) error {
	wrapped := sendErr(category, err)
	var reply *textproto.Error
	if errors.As(err, &reply) && reply.Code >= 500 && reply.Code <= 599 {
		if sendErr, ok := wrapped.(*SendError); ok {
			sendErr.Permanent = true
		}
	}
	return wrapped
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// Sender performs the SMTP conversation. The zero value uses the system
// certificate pool; tests inject RootCAs to trust a local test server.
type Sender struct {
	// RootCAs overrides the roots used to verify the SMTP server
	// certificate. nil means the system pool (the production setting).
	RootCAs *x509.CertPool
}

func (s *Sender) tlsConfig(cfg Config) *tls.Config {
	return &tls.Config{
		ServerName: cfg.Host,
		RootCAs:    s.RootCAs,
		MinVersion: tls.VersionTLS12,
	}
}

// Send delivers one message. Every failure is wrapped in a SendError with a
// category; the underlying error is preserved for logs.
func (s *Sender) Send(ctx context.Context, cfg Config, msg Message) error {
	if err := cfg.Validate(); err != nil {
		return &SendError{Category: CategoryConfig, Err: err}
	}
	if err := validateAddress("recipient address", msg.To); err != nil {
		return &SendError{Category: CategoryConfig, Err: err}
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		return &SendError{Category: CategoryConfig, Err: errors.New("subject must not contain line breaks")}
	}
	if err := ctx.Err(); err != nil {
		return &SendError{Category: CategoryConnect, Err: err}
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: cfg.Timeout}
	// One total budget for the whole send, counted from before the dial so
	// dial + TLS handshake + the SMTP conversation cannot each consume a
	// full timeout back to back.
	deadline := time.Now().Add(cfg.Timeout)

	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		// Dial failures are connectivity problems in every security mode;
		// only the TLS handshake below classifies as "tls".
		return sendErr(CategoryConnect, err)
	}
	if cfg.Security == SecuritySSL {
		_ = conn.SetDeadline(deadline)
		tconn := tls.Client(conn, s.tlsConfig(cfg))
		if err := tconn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return sendErr(CategoryTLS, err)
		}
		conn = tconn
	}
	defer func() { _ = conn.Close() }()

	// The same deadline keeps covering greetings, STARTTLS upgrade, auth,
	// envelope and DATA (it survives the TLS wrapper).
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return sendErr(CategoryProtocol, err)
	}
	defer func() { _ = client.Close() }()

	if cfg.Security == SecuritySTARTTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return &SendError{Category: CategoryTLS, Err: errors.New("server does not offer STARTTLS")}
		}
		if err := client.StartTLS(s.tlsConfig(cfg)); err != nil {
			return sendErr(CategoryTLS, err)
		}
	}

	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if cfg.Security == SecurityPlain {
			// PlainAuth refuses to transmit credentials over a non-TLS
			// connection unless the server is localhost. Plaintext mode is
			// an explicit operator choice for a trusted relay, so use an
			// unguarded PLAIN exchange there and leave the guard in place
			// for the TLS modes.
			auth = plainAuth{username: cfg.Username, password: cfg.Password}
		}
		if err := client.Auth(auth); err != nil {
			return sendErr(CategoryAuth, err)
		}
	}

	// Envelope addresses are bare addr-specs: display-name forms are legal
	// in headers but net/smtp would emit RCPT TO:<"Ops" <ops@corp>> and
	// every server answers 501. The To header keeps the original form.
	if err := client.Mail(rawAddress(cfg.From)); err != nil {
		return smtpReply(CategoryProtocol, err)
	}
	if err := client.Rcpt(rawAddress(msg.To)); err != nil {
		return smtpReply(CategoryProtocol, err)
	}
	writer, err := client.Data()
	if err != nil {
		return smtpReply(CategoryProtocol, err)
	}
	if _, err := writer.Write(buildMessage(cfg, msg)); err != nil {
		_ = writer.Close()
		return sendErr(CategoryProtocol, err)
	}
	if err := writer.Close(); err != nil {
		return smtpReply(CategoryProtocol, err)
	}
	// Some relays close the session after accepting DATA; a failing QUIT at
	// this point does not undo the accepted message.
	_ = client.Quit()
	return nil
}

// plainAuth is PLAIN without smtp.PlainAuth's TLS-only restriction. Only
// used for the explicit plaintext security mode.
type plainAuth struct {
	username string
	password string
}

func (a plainAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a plainAuth) Next([]byte, bool) ([]byte, error) {
	return nil, errors.New("unexpected continuation from server")
}

// rawAddress strips a display name so the address can be used in an SMTP
// envelope. Inputs that fail to parse are returned unchanged; they were
// already validated by the caller and will fail loudly at the protocol
// level.
func rawAddress(addr string) string {
	if parsed, err := mail.ParseAddress(addr); err == nil {
		return parsed.Address
	}
	return addr
}

// buildMessage renders the RFC 5322 envelope body. net/smtp's Data writer
// applies CRLF conversion and dot-stuffing, so the body is written with
// plain newlines.
func buildMessage(cfg Config, msg Message) []byte {
	var b strings.Builder
	from := mail.Address{Name: cfg.FromName, Address: rawAddress(cfg.From)}
	b.WriteString("From: " + from.String() + "\n")
	// Encode a non-ASCII display name (RFC 2047) instead of dropping the
	// original string into the header.
	to := mail.Address{Address: rawAddress(msg.To)}
	if parsed, err := mail.ParseAddress(msg.To); err == nil {
		to = *parsed
	}
	b.WriteString("To: " + to.String() + "\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", msg.Subject) + "\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\n")
	b.WriteString("MIME-Version: 1.0\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\n")
	b.WriteString("\n")
	b.WriteString(strings.ReplaceAll(msg.Body, "\r\n", "\n"))
	b.WriteString("\n")
	return []byte(b.String())
}
