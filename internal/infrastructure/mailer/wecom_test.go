package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeWeCom is a minimal stand-in for qyapi.weixin.qq.com: it records
// every call and replays a scripted errcode sequence for compose_send.
type fakeWeCom struct {
	URL          string
	mu           sync.Mutex
	calls        []wecomCall
	tokens       int
	tokenErrCode int
	tokenHang    time.Duration
	expiresIn    int64
	sendCodes    []int
	sendMsg      string
	oversize     bool
	status       int
	hang         time.Duration
}

type wecomCall struct {
	path  string
	query string
	body  string
}

func newFakeWeCom(t *testing.T) *fakeWeCom {
	t.Helper()
	fake := &fakeWeCom{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.calls = append(fake.calls, wecomCall{path: r.URL.Path, query: r.URL.RawQuery, body: string(raw)})
		fake.mu.Unlock()
		if fake.hang > 0 {
			time.Sleep(fake.hang)
		}
		w.Header().Set("Content-Type", "application/json")
		if fake.status != 0 && fake.status != http.StatusOK {
			w.WriteHeader(fake.status)
			_, _ = w.Write([]byte(`{"errcode":-1,"errmsg":"upstream failure"}`))
			return
		}
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			if fake.tokenHang > 0 {
				time.Sleep(fake.tokenHang)
			}
			fake.mu.Lock()
			fake.tokens++
			n := fake.tokens
			code := fake.tokenErrCode
			expiresIn := fake.expiresIn
			fake.mu.Unlock()
			if expiresIn == 0 {
				expiresIn = 7200
			}
			if code != 0 {
				_, _ = fmt.Fprintf(w, `{"errcode":%d,"errmsg":"token rejected"}`, code)
				return
			}
			_, _ = fmt.Fprintf(w, `{"errcode":0,"errmsg":"ok","access_token":"tok-%d","expires_in":%d}`, n, expiresIn)
		case "/cgi-bin/exmail/app/compose_send":
			if fake.oversize {
				_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"`))
				_, _ = w.Write([]byte(strings.Repeat("a", wecomMaxResponseBytes+1)))
				_, _ = w.Write([]byte(`"}`))
				return
			}
			code := 0
			fake.mu.Lock()
			if len(fake.sendCodes) > 0 {
				code = fake.sendCodes[0]
				fake.sendCodes = fake.sendCodes[1:]
			}
			fake.mu.Unlock()
			msg := fake.sendMsg
			if msg == "" {
				msg = "ok"
			}
			_, _ = fmt.Fprintf(w, `{"errcode":%d,"errmsg":%q}`, code, msg)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	fake.URL = srv.URL
	return fake
}

func (f *fakeWeCom) snapshot() ([]wecomCall, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wecomCall(nil), f.calls...), f.tokens
}

func wecomTestConfig() WeComConfig {
	return WeComConfig{CorpID: "ww123", AgentSecret: "sec-abc", Timeout: 5 * time.Second}
}

func TestWeComConfigValidate(t *testing.T) {
	cases := []struct {
		name string
		cfg  WeComConfig
		ok   bool
	}{
		{"complete", wecomTestConfig(), true},
		{"no corp id", WeComConfig{AgentSecret: "s", Timeout: time.Second}, false},
		{"no secret", WeComConfig{CorpID: "ww", Timeout: time.Second}, false},
		{"corp id with whitespace", WeComConfig{CorpID: "ww 1", AgentSecret: "s", Timeout: time.Second}, false},
		{"secret with newline", WeComConfig{CorpID: "ww", AgentSecret: "s\nX: y", Timeout: time.Second}, false},
		{"zero timeout", WeComConfig{CorpID: "ww", AgentSecret: "s"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.ok && err != nil {
				t.Fatalf("expected valid config, got %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestWeComSendDeliversPlainTextAndCachesToken(t *testing.T) {
	fake := newFakeWeCom(t)
	s := &WeComSender{BaseURL: fake.URL}
	cfg := wecomTestConfig()
	msg := Message{To: `"Ops" <ops@example.com>`, Subject: "主题", Body: "正文"}

	for i := 0; i < 2; i++ {
		if err := s.Send(context.Background(), cfg, msg); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	calls, tokens := fake.snapshot()
	if tokens != 1 {
		t.Fatalf("a valid token must be reused, token fetches: %d", tokens)
	}
	var sent []wecomCall
	for _, c := range calls {
		if c.path == "/cgi-bin/exmail/app/compose_send" {
			sent = append(sent, c)
		}
	}
	if len(sent) != 2 {
		t.Fatalf("expected two compose calls, got %d", len(sent))
	}
	if !strings.Contains(sent[0].query, "access_token=tok-1") {
		t.Fatalf("compose call must carry the access token, query: %q", sent[0].query)
	}
	var payload struct {
		To struct {
			Emails []string `json:"emails"`
		} `json:"to"`
		Subject     string `json:"subject"`
		Content     string `json:"content"`
		ContentType string `json:"content_type"`
	}
	if err := json.Unmarshal([]byte(sent[0].body), &payload); err != nil {
		t.Fatalf("compose body is not JSON: %v (%q)", err, sent[0].body)
	}
	if len(payload.To.Emails) != 1 || payload.To.Emails[0] != "ops@example.com" {
		t.Fatalf("recipient must be the bare address, got %+v", payload.To.Emails)
	}
	if payload.Subject != "主题" || payload.Content != "正文" || payload.ContentType != "text" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}

func TestWeComSendRefreshesTokenAfterExpiry(t *testing.T) {
	fake := newFakeWeCom(t)
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	now := base
	s := &WeComSender{BaseURL: fake.URL, now: func() time.Time { return now }}
	cfg := wecomTestConfig()
	msg := Message{To: "ops@example.com", Subject: "s", Body: "b"}

	if err := s.Send(context.Background(), cfg, msg); err != nil {
		t.Fatalf("first send: %v", err)
	}
	now = base.Add(3 * time.Hour) // past expires_in minus the refresh margin
	if err := s.Send(context.Background(), cfg, msg); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if _, tokens := fake.snapshot(); tokens != 2 {
		t.Fatalf("an expired token must be refetched, token fetches: %d", tokens)
	}
}

func TestWeComSendRetriesOnceOnRejectedToken(t *testing.T) {
	fake := newFakeWeCom(t)
	fake.sendCodes = []int{42001, 0}
	s := &WeComSender{BaseURL: fake.URL}

	if err := s.Send(context.Background(), wecomTestConfig(), Message{
		To: "ops@example.com", Subject: "s", Body: "b",
	}); err != nil {
		t.Fatalf("a rejected token must be refreshed and retried, got %v", err)
	}
	if _, tokens := fake.snapshot(); tokens != 2 {
		t.Fatalf("expected a token refresh, token fetches: %d", tokens)
	}
}

func TestWeComSendClassifiesErrcodes(t *testing.T) {
	cases := []struct {
		code int
		want string
	}{
		{40001, CategoryAuth},
		{40013, CategoryAuth},
		{40014, CategoryAuth},
		{45009, CategoryRateLimited},
		{301002, CategoryProtocol},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			fake := newFakeWeCom(t)
			fake.sendCodes = []int{tc.code, tc.code}
			s := &WeComSender{BaseURL: fake.URL}
			err := s.Send(context.Background(), wecomTestConfig(), Message{
				To: "ops@example.com", Subject: "s", Body: "b",
			})
			var sendErr *SendError
			if !errors.As(err, &sendErr) {
				t.Fatalf("expected a SendError, got %v", err)
			}
			if sendErr.Category != tc.want {
				t.Fatalf("category: got %q want %q (%v)", sendErr.Category, tc.want, err)
			}
			if !strings.Contains(err.Error(), fmt.Sprint(tc.code)) {
				t.Fatalf("error must name the errcode, got %q", err.Error())
			}
		})
	}
}

func TestWeComTokenFetchFailureIsClassified(t *testing.T) {
	cases := []struct {
		code int
		want string
	}{
		{40013, CategoryAuth},
		{45009, CategoryRateLimited},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			fake := newFakeWeCom(t)
			fake.tokenErrCode = tc.code
			s := &WeComSender{BaseURL: fake.URL}
			err := s.Send(context.Background(), wecomTestConfig(), Message{
				To: "ops@example.com", Subject: "s", Body: "b",
			})
			if got := categoryOf(err); got != tc.want {
				t.Fatalf("category: got %q want %q (%v)", got, tc.want, err)
			}
			// A failed token fetch must stop before any send attempt.
			calls, _ := fake.snapshot()
			for _, c := range calls {
				if c.path == "/cgi-bin/exmail/app/compose_send" {
					t.Fatalf("no compose call may happen without a token: %+v", calls)
				}
			}
		})
	}
}

func TestWeComSendClassifiesTransportFailures(t *testing.T) {
	t.Run("http server error is retryable", func(t *testing.T) {
		fake := newFakeWeCom(t)
		fake.status = http.StatusInternalServerError
		s := &WeComSender{BaseURL: fake.URL}
		err := s.Send(context.Background(), wecomTestConfig(), Message{
			To: "ops@example.com", Subject: "s", Body: "b",
		})
		var sendErr *SendError
		if !errors.As(err, &sendErr) || sendErr.Category != CategoryProtocol {
			t.Fatalf("category: got %q (%v)", categoryOf(err), err)
		}
		if sendErr.Permanent {
			t.Fatal("a 5xx upstream error may heal on retry; it must stay retryable")
		}
	})

	t.Run("http client error is permanent", func(t *testing.T) {
		fake := newFakeWeCom(t)
		fake.status = http.StatusBadRequest
		s := &WeComSender{BaseURL: fake.URL}
		err := s.Send(context.Background(), wecomTestConfig(), Message{
			To: "ops@example.com", Subject: "s", Body: "b",
		})
		var sendErr *SendError
		if !errors.As(err, &sendErr) || sendErr.Category != CategoryProtocol {
			t.Fatalf("category: got %q (%v)", categoryOf(err), err)
		}
		if !sendErr.Permanent {
			t.Fatal("a 4xx upstream rejection cannot heal without a payload change; it must be permanent")
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		s := &WeComSender{BaseURL: "http://127.0.0.1:1"}
		err := s.Send(context.Background(), wecomTestConfig(), Message{
			To: "ops@example.com", Subject: "s", Body: "b",
		})
		if got := categoryOf(err); got != CategoryConnect {
			t.Fatalf("category: got %q want %q (%v)", got, CategoryConnect, err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		fake := newFakeWeCom(t)
		fake.hang = 400 * time.Millisecond
		s := &WeComSender{BaseURL: fake.URL}
		cfg := wecomTestConfig()
		cfg.Timeout = 100 * time.Millisecond
		err := s.Send(context.Background(), cfg, Message{
			To: "ops@example.com", Subject: "s", Body: "b",
		})
		if got := categoryOf(err); got != CategoryTimeout {
			t.Fatalf("category: got %q want %q (%v)", got, CategoryTimeout, err)
		}
	})
}

func TestWeComSendNeverLeaksCredentials(t *testing.T) {
	fake := newFakeWeCom(t)
	// A hostile or chatty endpoint echoes the access token, the app secret
	// and the URL it was called with; none may reach the error chain.
	fake.sendCodes = []int{301002, 301002}
	fake.sendMsg = "rejected access_token=tok-1 corpsecret=sec-abc " +
		"url=/cgi-bin/exmail/app/compose_send?access_token=tok-1"
	s := &WeComSender{BaseURL: fake.URL}

	err := s.Send(context.Background(), wecomTestConfig(), Message{
		To: "ops@example.com", Subject: "s", Body: "b",
	})
	if err == nil {
		t.Fatal("expected a failure")
	}
	text := err.Error()
	for _, secret := range []string{"tok-1", "sec-abc"} {
		if strings.Contains(text, secret) {
			t.Fatalf("error leaked %q: %s", secret, text)
		}
	}

	fake2 := newFakeWeCom(t)
	fake2.status = http.StatusBadGateway
	s2 := &WeComSender{BaseURL: fake2.URL}
	err = s2.Send(context.Background(), wecomTestConfig(), Message{
		To: "ops@example.com", Subject: "s", Body: "b",
	})
	if err != nil && strings.Contains(err.Error(), "access_token=") {
		t.Fatalf("error leaked the request URL: %s", err.Error())
	}
}

func TestWeComSendRejectsBadInput(t *testing.T) {
	s := &WeComSender{BaseURL: "http://127.0.0.1:1"}
	cfg := wecomTestConfig()
	cases := []struct {
		name string
		cfg  WeComConfig
		msg  Message
	}{
		{"incomplete config", WeComConfig{}, Message{To: "ops@example.com", Subject: "s", Body: "b"}},
		{"bad recipient", cfg, Message{To: "not-an-address", Subject: "s", Body: "b"}},
		{"subject injection", cfg, Message{To: "ops@example.com", Subject: "a\r\nBcc: x@y", Body: "b"}},
		{
			"oversized body", cfg,
			Message{To: "ops@example.com", Subject: "s", Body: strings.Repeat("x", wecomMaxBodyBytes+1)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := s.Send(context.Background(), tc.cfg, tc.msg)
			if got := categoryOf(err); got != CategoryConfig {
				t.Fatalf("category: got %q want %q (%v)", got, CategoryConfig, err)
			}
		})
	}
}

func categoryOf(err error) string {
	var sendErr *SendError
	if errors.As(err, &sendErr) {
		return sendErr.Category
	}
	return ""
}

func TestWeComTokenCacheBoundToConfigIdentity(t *testing.T) {
	fake := newFakeWeCom(t)
	s := &WeComSender{BaseURL: fake.URL}
	msg := Message{To: "ops@example.com", Subject: "s", Body: "b"}

	cfgA := wecomTestConfig()
	if err := s.Send(context.Background(), cfgA, msg); err != nil {
		t.Fatalf("send A: %v", err)
	}
	if err := s.Send(context.Background(), cfgA, msg); err != nil {
		t.Fatalf("send A again: %v", err)
	}
	if _, tokens := fake.snapshot(); tokens != 1 {
		t.Fatalf("same identity must reuse the token, fetches: %d", tokens)
	}

	// Switching the app secret in the settings must take effect on the next
	// send instead of after the cached token expires: the token was minted
	// for another app identity.
	cfgB := wecomTestConfig()
	cfgB.AgentSecret = "sec-other"
	if err := s.Send(context.Background(), cfgB, msg); err != nil {
		t.Fatalf("send B: %v", err)
	}
	calls, tokens := fake.snapshot()
	if tokens != 2 {
		t.Fatalf("a new identity must force a token refresh, fetches: %d", tokens)
	}
	var lastSend string
	for _, c := range calls {
		if c.path == "/cgi-bin/exmail/app/compose_send" {
			lastSend = c.query
		}
	}
	if !strings.Contains(lastSend, "access_token=tok-2") {
		t.Fatalf("the send after the switch must use the new identity token, query: %q", lastSend)
	}

	// The corp id alone is an identity component too: keeping the secret
	// but switching enterprises must force a refresh as well.
	cfgC := cfgB
	cfgC.CorpID = "ww-other"
	if err := s.Send(context.Background(), cfgC, msg); err != nil {
		t.Fatalf("send C: %v", err)
	}
	calls, tokens = fake.snapshot()
	if tokens != 3 {
		t.Fatalf("a new corp id must force a token refresh, fetches: %d", tokens)
	}
	lastSend = ""
	for _, c := range calls {
		if c.path == "/cgi-bin/exmail/app/compose_send" {
			lastSend = c.query
		}
	}
	if !strings.Contains(lastSend, "access_token=tok-3") {
		t.Fatalf("the send after the corp switch must use the fresh token, query: %q", lastSend)
	}
}

func TestWeComConcurrentSendsShareOneToken(t *testing.T) {
	fake := newFakeWeCom(t)
	fake.tokenHang = 50 * time.Millisecond
	s := &WeComSender{BaseURL: fake.URL}
	cfg := wecomTestConfig()

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Send(context.Background(), cfg, Message{To: "ops@example.com", Subject: "s", Body: "b"})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent send: %v", err)
		}
	}
	if _, tokens := fake.snapshot(); tokens != 1 {
		t.Fatalf("concurrent sends must serialize into one gettoken, fetches: %d", tokens)
	}
}

func TestWeComShortTokenTTLHalvesMargin(t *testing.T) {
	fake := newFakeWeCom(t)
	fake.expiresIn = 60
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	now := base
	s := &WeComSender{BaseURL: fake.URL, now: func() time.Time { return now }}
	cfg := wecomTestConfig()
	msg := Message{To: "ops@example.com", Subject: "s", Body: "b"}

	if err := s.Send(context.Background(), cfg, msg); err != nil {
		t.Fatalf("first send: %v", err)
	}
	// ttl 60s with the margin halved to 30s: still cached just before it.
	now = base.Add(29 * time.Second)
	if err := s.Send(context.Background(), cfg, msg); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if _, tokens := fake.snapshot(); tokens != 1 {
		t.Fatalf("the short-TTL token must still be cached at 29s, fetches: %d", tokens)
	}
	// Past 30s the margin has consumed the token's usable life.
	now = base.Add(31 * time.Second)
	if err := s.Send(context.Background(), cfg, msg); err != nil {
		t.Fatalf("third send: %v", err)
	}
	if _, tokens := fake.snapshot(); tokens != 2 {
		t.Fatalf("the short-TTL token must refresh after its margin, fetches: %d", tokens)
	}
}

func TestWeComOversizedResponseIsProtocolError(t *testing.T) {
	fake := newFakeWeCom(t)
	fake.oversize = true
	s := &WeComSender{BaseURL: fake.URL}
	err := s.Send(context.Background(), wecomTestConfig(), Message{
		To: "ops@example.com", Subject: "s", Body: "b",
	})
	if got := categoryOf(err); got != CategoryProtocol {
		t.Fatalf("category: got %q want %q (%v)", got, CategoryProtocol, err)
	}
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("the oversized-response error must say so, got %v", err)
	}
}

func TestWeComDoesNotFollowRedirects(t *testing.T) {
	var redirected int
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		redirected++
	}))
	defer target.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer src.Close()

	s := &WeComSender{BaseURL: src.URL}
	err := s.Send(context.Background(), WeComConfig{
		CorpID: "ww", AgentSecret: "s", Timeout: 5 * time.Second,
	}, Message{To: "ops@example.com", Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("a redirect must surface as a protocol error, got %v", err)
	}
	if redirected != 0 {
		t.Fatalf("the redirect target must never be contacted, hits: %d", redirected)
	}
}
