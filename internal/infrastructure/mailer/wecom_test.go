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
	URL       string
	mu        sync.Mutex
	calls     []wecomCall
	tokens    int
	sendCodes []int
	sendMsg   string
	status    int
	hang      time.Duration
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
			fake.mu.Lock()
			fake.tokens++
			n := fake.tokens
			fake.mu.Unlock()
			fmt.Fprintf(w, `{"errcode":0,"errmsg":"ok","access_token":"tok-%d","expires_in":7200}`, n)
		case "/cgi-bin/exmail/app/compose_send":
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
			fmt.Fprintf(w, `{"errcode":%d,"errmsg":%q}`, code, msg)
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

func TestWeComSendClassifiesTransportFailures(t *testing.T) {
	t.Run("http status", func(t *testing.T) {
		fake := newFakeWeCom(t)
		fake.status = http.StatusInternalServerError
		s := &WeComSender{BaseURL: fake.URL}
		err := s.Send(context.Background(), wecomTestConfig(), Message{
			To: "ops@example.com", Subject: "s", Body: "b",
		})
		if got := categoryOf(err); got != CategoryProtocol {
			t.Fatalf("category: got %q want %q (%v)", got, CategoryProtocol, err)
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
	fake.sendMsg = "rejected access_token=tok-1 corpsecret=sec-abc url=/cgi-bin/exmail/app/compose_send?access_token=tok-1"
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
		{"oversized body", cfg, Message{To: "ops@example.com", Subject: "s", Body: strings.Repeat("x", wecomMaxBodyBytes+1)}},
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
