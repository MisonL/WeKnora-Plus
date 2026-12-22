package mailer

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSMTP is a minimal in-process SMTP server: enough of the protocol to
// exercise the sender's three security modes and its failure classification.
type fakeSMTP struct {
	ln       net.Listener
	msg      chan string
	envelope chan string
}

type fakeOptions struct {
	// mode is "plain", "starttls" or "ssl" (listener already TLS).
	mode         string
	failAuth     bool
	offerTLS     bool // advertise STARTTLS in EHLO
	tlsConfig    *tls.Config
	silentDialer bool // accept but never send the greeting
	// rcptCode, when non-zero, refuses every RCPT TO with that SMTP reply
	// code (4xx transient, 5xx permanent).
	rcptCode int
}

func newFakeSMTP(t *testing.T, opts fakeOptions) *fakeSMTP {
	t.Helper()
	var ln net.Listener
	var err error
	if opts.mode == "ssl" {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", opts.tlsConfig)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fake := &fakeSMTP{ln: ln, msg: make(chan string, 4), envelope: make(chan string, 8)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFake(conn, opts, fake.msg, fake.envelope)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return fake
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) waitMessage(t *testing.T) string {
	t.Helper()
	select {
	case m := <-f.msg:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the SMTP message")
		return ""
	}
}

func serveFake(conn net.Conn, opts fakeOptions, out chan<- string, envelope chan<- string) {
	defer func() { _ = conn.Close() }()
	if opts.silentDialer {
		// Hold the connection without greeting so the client trips its
		// deadline while waiting for 220.
		time.Sleep(5 * time.Second)
		return
	}
	write := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
	write("220 fake ESMTP")
	r := bufio.NewReader(conn)
	upgraded := opts.mode == "ssl"
	authedOnce := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			if !upgraded && opts.offerTLS {
				write("250-fake")
				write("250 STARTTLS")
			} else {
				write("250 fake")
			}
		case upper == "STARTTLS":
			write("220 ready to start TLS")
			tconn := tls.Server(conn, opts.tlsConfig)
			if err := tconn.Handshake(); err != nil {
				return
			}
			conn = tconn
			r = bufio.NewReader(conn)
			upgraded = true
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			if opts.failAuth {
				write("535 5.7.8 authentication credentials invalid")
				continue
			}
			authedOnce = true
			write("235 2.7.0 accepted")
		case strings.HasPrefix(upper, "MAIL FROM:"), strings.HasPrefix(upper, "RCPT TO:"):
			select {
			case envelope <- cmd:
			default:
			}
			if opts.rcptCode != 0 {
				write(strconv.Itoa(opts.rcptCode) + " rejected by policy")
				continue
			}
			if !authedOnce && opts.failAuth {
				write("530 5.7.0 authentication required")
				continue
			}
			// A server that advertised STARTTLS refuses the envelope in
			// cleartext, so the success test fails if the client skips the
			// upgrade.
			if opts.offerTLS && !upgraded {
				write("530 5.7.0 must issue a STARTTLS command first")
				continue
			}
			write("250 OK")
		case upper == "DATA":
			write("354 go ahead")
			var data strings.Builder
			for {
				dl, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				data.WriteString(dl)
			}
			write("250 queued")
			out <- data.String()
		case upper == "QUIT":
			write("221 bye")
			return
		default:
			write("250 OK")
		}
	}
}

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func baseConfig(port int, security string) Config {
	return Config{
		Host:     "127.0.0.1",
		Port:     port,
		Security: security,
		From:     "noreply@example.com",
		FromName: "通知中心",
		Timeout:  5 * time.Second,
	}
}

func requireCategory(t *testing.T, err error, want string) {
	t.Helper()
	var sendErr *SendError
	if !errors.As(err, &sendErr) {
		t.Fatalf("expected *SendError, got %v", err)
	}
	if sendErr.Category != want {
		t.Fatalf("expected category %q, got %q (%v)", want, sendErr.Category, err)
	}
}

func TestConfigValidate(t *testing.T) {
	ok := Config{
		Host:     "smtp.example.com",
		Port:     587,
		Security: SecuritySTARTTLS,
		From:     "bot@example.com",
		Timeout:  time.Second,
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("baseline config must validate: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing host", func(c *Config) { c.Host = "" }},
		{"host whitespace", func(c *Config) { c.Host = "smtp example.com" }},
		{"port range", func(c *Config) { c.Port = 0 }},
		{"unknown security", func(c *Config) { c.Security = "tls" }},
		{"missing from", func(c *Config) { c.From = "" }},
		{"invalid from", func(c *Config) { c.From = "not-an-address" }},
		{"from newline", func(c *Config) { c.From = "a@b.c\nBcc: x@y.z" }},
		{"from name newline", func(c *Config) { c.FromName = "x\r\nBcc: y" }},
		{"zero timeout", func(c *Config) { c.Timeout = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ok
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestSendPlainDeliversUnicodeSubject(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain"})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecurityPlain)

	subject := "邀请你加入测试空间"
	body := "第一行\n第二行 https://example.com/join?token=abc"
	if err := sender.Send(context.Background(), cfg, Message{
		To: "user@example.com", Subject: subject, Body: body,
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	data := fake.waitMessage(t)
	if !strings.Contains(data, "Subject: =?utf-8?") {
		t.Fatalf("unicode subject must be encoded, got:\n%s", data)
	}
	if !strings.Contains(data, "From: =?utf-8?") {
		t.Fatalf("unicode sender name must be encoded, got:\n%s", data)
	}
	if !strings.Contains(data, "Content-Type: text/plain; charset=UTF-8") {
		t.Fatalf("plain-text content type missing:\n%s", data)
	}
	if !strings.Contains(data, "https://example.com/join?token=abc") {
		t.Fatalf("body missing:\n%s", data)
	}
}

func TestSendNormalizesDisplayNameEnvelope(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain"})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecurityPlain)

	if err := sender.Send(context.Background(), cfg, Message{
		To: `"Ops Desk" <ops@example.com>`, Subject: "s", Body: "b",
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	var sawMail, sawRcpt bool
	for i := 0; i < 2; i++ {
		select {
		case cmd := <-fake.envelope:
			if strings.HasPrefix(strings.ToUpper(cmd), "MAIL FROM:") {
				sawMail = true
				if cmd != "MAIL FROM:<noreply@example.com>" {
					t.Fatalf("MAIL FROM must carry the bare sender, got %q", cmd)
				}
			}
			if strings.HasPrefix(strings.ToUpper(cmd), "RCPT TO:") {
				sawRcpt = true
				if cmd != "RCPT TO:<ops@example.com>" {
					t.Fatalf("RCPT TO must carry the bare recipient, got %q", cmd)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the envelope")
		}
	}
	if !sawMail || !sawRcpt {
		t.Fatalf("envelope commands missing: mail=%v rcpt=%v", sawMail, sawRcpt)
	}
}

func TestSendEncodesUnicodeRecipientDisplayName(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain"})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecurityPlain)

	if err := sender.Send(context.Background(), cfg, Message{
		To: `"运维组" <ops@example.com>`, Subject: "s", Body: "b",
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	data := fake.waitMessage(t)
	if !strings.Contains(data, "To: =?utf-8?") {
		t.Fatalf("a non-ASCII display name must be RFC 2047 encoded, got:\n%s", data)
	}
	if !strings.Contains(data, "<ops@example.com>") {
		t.Fatalf("the address must survive encoding, got:\n%s", data)
	}
}

func TestSendRejectsHeaderInjection(t *testing.T) {
	sender := &Sender{}
	cfg := baseConfig(25, SecurityPlain)

	err := sender.Send(context.Background(), cfg, Message{
		To: "user@example.com\r\nBcc: evil@example.com", Subject: "hi", Body: "b",
	})
	requireCategory(t, err, CategoryConfig)

	err = sender.Send(context.Background(), cfg, Message{
		To: "user@example.com", Subject: "hi\r\nBcc: evil@example.com", Body: "b",
	})
	requireCategory(t, err, CategoryConfig)
}

func TestSendConnectFailureIsClassified(t *testing.T) {
	// Reserve a port and close it so the dial is refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	sender := &Sender{}
	cfg := baseConfig(port, SecurityPlain)
	cfg.Timeout = 2 * time.Second
	err = sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryConnect)

	// The ssl mode dials before it wraps TLS, so an unreachable host is a
	// connect failure, not a certificate problem.
	cfg = baseConfig(port, SecuritySSL)
	cfg.Timeout = 2 * time.Second
	err = sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryConnect)
}

func TestSendTimeoutIsClassified(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain", silentDialer: true})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecurityPlain)
	cfg.Timeout = 200 * time.Millisecond

	err := sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryTimeout)
}

func TestSendAuthFailureIsClassified(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain", failAuth: true})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecurityPlain)
	cfg.Username = "bot"
	cfg.Password = "wrong"

	err := sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryAuth)
}

// TestPlainAuthPayload pins the custom PLAIN exchange used for the
// plaintext mode. smtp.PlainAuth also allows cleartext to loopback, so the
// end-to-end auth test cannot distinguish the two; this test fails if the
// custom implementation is swapped for smtp.PlainAuth or broken.
func TestPlainAuthPayload(t *testing.T) {
	auth := plainAuth{username: "bot", password: "pw"}
	mech, payload, err := auth.Start(&smtp.ServerInfo{Name: "relay.internal", TLS: false})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if mech != "PLAIN" {
		t.Fatalf("mechanism: %q", mech)
	}
	if string(payload) != "\x00bot\x00pw" {
		t.Fatalf("payload: %q", payload)
	}
	if _, err := auth.Next(nil, true); err == nil {
		t.Fatal("a server continuation must be rejected")
	}
}

func TestSendSTARTTLSUpgradesAndDelivers(t *testing.T) {
	cert, pool := testCert(t)
	fake := newFakeSMTP(t, fakeOptions{
		mode:      "plain",
		offerTLS:  true,
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	})
	sender := &Sender{RootCAs: pool}
	cfg := baseConfig(fake.port(), SecuritySTARTTLS)

	if err := sender.Send(context.Background(), cfg, Message{
		To: "u@example.com", Subject: "starttls", Body: "over tls",
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if data := fake.waitMessage(t); !strings.Contains(data, "over tls") {
		t.Fatalf("body missing:\n%s", data)
	}
}

func TestSendSTARTTLSMissingExtensionIsClassified(t *testing.T) {
	fake := newFakeSMTP(t, fakeOptions{mode: "plain", offerTLS: false})
	sender := &Sender{}
	cfg := baseConfig(fake.port(), SecuritySTARTTLS)

	err := sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryTLS)
}

// A server that accepts TCP but stalls before finishing the TLS handshake
// must hit the total deadline (CategoryTimeout), not hang until the peer
// goes away. Deleting SetDeadline/HandshakeContext before the handshake
// leaves this test blocked and failing on the client-side timeout only
// after the fake closes.
func TestSendSSLHandshakeStallTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// Hold the connection without ever answering the ClientHello.
		time.Sleep(3 * time.Second)
		_ = conn.Close()
	}()

	sender := &Sender{}
	cfg := baseConfig(ln.Addr().(*net.TCPAddr).Port, SecuritySSL)
	cfg.Timeout = 200 * time.Millisecond

	start := time.Now()
	err = sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryTimeout)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the deadline must bound the stalled handshake, took %v", elapsed)
	}
}

func TestSendImplicitSSLDelivers(t *testing.T) {
	cert, pool := testCert(t)
	fake := newFakeSMTP(t, fakeOptions{
		mode:      "ssl",
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	})
	sender := &Sender{RootCAs: pool}
	cfg := baseConfig(fake.port(), SecuritySSL)

	if err := sender.Send(context.Background(), cfg, Message{
		To: "u@example.com", Subject: "ssl", Body: "wrapped",
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if data := fake.waitMessage(t); !strings.Contains(data, "wrapped") {
		t.Fatalf("body missing:\n%s", data)
	}
}

func TestSendSSLUntrustedCertificateIsTLSError(t *testing.T) {
	cert, _ := testCert(t)
	fake := newFakeSMTP(t, fakeOptions{
		mode:      "ssl",
		tlsConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	})
	sender := &Sender{} // system roots: the self-signed cert must fail
	cfg := baseConfig(fake.port(), SecuritySSL)
	cfg.Timeout = 2 * time.Second

	err := sender.Send(context.Background(), cfg, Message{To: "u@example.com", Subject: "s", Body: "b"})
	requireCategory(t, err, CategoryTLS)
}

func TestRenderTemplates(t *testing.T) {
	subject, body, err := Render(TemplateVerificationCode, "zh-CN", map[string]string{
		"Code": "123456", "ExpiresMinutes": "10",
	})
	if err != nil {
		t.Fatalf("render zh: %v", err)
	}
	if !strings.Contains(subject, "验证码") || !strings.Contains(body, "123456") {
		t.Fatalf("zh verification template wrong: %q / %q", subject, body)
	}

	subject, body, err = Render(TemplatePasswordReset, "fr", map[string]string{
		"ResetURL": "https://example.com/reset?t=x", "ExpiresMinutes": "30",
	})
	if err != nil {
		t.Fatalf("render fallback: %v", err)
	}
	if !strings.Contains(subject, "Reset your WeKnora-Plus password") {
		t.Fatalf("en fallback subject wrong: %q", subject)
	}
	if !strings.Contains(body, "https://example.com/reset?t=x") {
		t.Fatalf("reset URL missing: %q", body)
	}

	if _, _, err := Render("nope", "en", nil); err == nil {
		t.Fatal("unknown template must fail")
	}

	// A missing required variable must fail the render so a bad queued
	// payload stops retrying instead of emailing an empty link or code.
	if _, _, err := Render(TemplateNotice, "en", map[string]string{"Title": "T"}); err == nil {
		t.Fatal("a missing required variable must fail the render")
	}
	if _, _, err := Render(TemplateNotice, "en", map[string]string{
		"Title": "T", "Body": "  ",
	}); err == nil {
		t.Fatal("a blank required variable must fail the render")
	}

	if _, body, err := Render(TemplateNotice, "en", map[string]string{"Title": "T", "Body": "B"}); err != nil ||
		!strings.Contains(body, "B") {
		t.Fatalf("notice template: %v %q", err, body)
	}
}

func TestVerificationCodeTemplateCoversSixLocales(t *testing.T) {
	cases := []struct {
		locale string
		marker string
	}{
		{"zh-CN", "验证码"},
		{"zh-TW", "驗證碼"},
		{"en-US", "verification code"},
		{"ja-JP", "認証コード"},
		{"ko-KR", "인증 코드"},
		{"ru-RU", "Код подтверждения"},
	}
	for _, tc := range cases {
		subject, body, err := Render(TemplateVerificationCode, tc.locale, map[string]string{
			"Code": "123456", "ExpiresMinutes": "10",
		})
		if err != nil {
			t.Fatalf("render %s: %v", tc.locale, err)
		}
		if !strings.Contains(subject, tc.marker) {
			t.Fatalf("%s subject %q does not contain %q", tc.locale, subject, tc.marker)
		}
		if !strings.Contains(body, "123456") || !strings.Contains(body, "10") {
			t.Fatalf("%s body missing code or expiry: %q", tc.locale, body)
		}
	}
}

// A template variable containing a line break would inject headers into
// the subject; Render must reject it so the queue treats it as a bad
// payload instead of retrying a send that can never succeed.
func TestRenderRejectsSubjectHeaderInjection(t *testing.T) {
	_, _, err := Render(TemplateInvitation, "zh", map[string]string{
		"TenantName": "A\nBcc: evil@example.com", "InviterName": "I",
		"InviteURL": "https://x/login", "ExpiresAt": "tomorrow",
	})
	if err == nil {
		t.Fatal("a subject with line breaks must fail the render")
	}
}

// SMTP replies carry the retry contract in the status code: a 4xx reply is
// transient (greylisting, mailbox busy) and worth a queue retry, a 5xx
// reply rejects the message permanently and must go straight to the dead
// letter instead of burning the retry budget.
func TestSendClassifiesSMTPRejections(t *testing.T) {
	cases := []struct {
		code      int
		permanent bool
	}{
		{550, true},
		{554, true},
		{450, false},
		{451, false},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			fake := newFakeSMTP(t, fakeOptions{mode: "plain", rcptCode: tc.code})
			cfg := baseConfig(fake.port(), SecurityPlain)
			err := (&Sender{}).Send(context.Background(), cfg, Message{
				To: "u@example.com", Subject: "s", Body: "b",
			})
			var sendErr *SendError
			if !errors.As(err, &sendErr) {
				t.Fatalf("expected a SendError, got %v", err)
			}
			if sendErr.Category != CategoryProtocol {
				t.Fatalf("category: %q", sendErr.Category)
			}
			if sendErr.Permanent != tc.permanent {
				t.Fatalf("permanent: got %v want %v", sendErr.Permanent, tc.permanent)
			}
		})
	}
}
