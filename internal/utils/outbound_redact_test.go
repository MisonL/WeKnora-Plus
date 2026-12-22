package utils

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedactURLQuery(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "wecom corpsecret",
			in:   "https://qyapi.weixin.qq.com/cgi-bin/gettoken?corpid=corp-1&corpsecret=placeholder-credential",
			want: "https://qyapi.weixin.qq.com/cgi-bin/gettoken?corpid=corp-1&corpsecret=%2A%2A%2A",
		},
		{
			name: "access token",
			in:   "https://qyapi.weixin.qq.com/cgi-bin/message/send?access_token=placeholder-credential&debug=1",
			want: "https://qyapi.weixin.qq.com/cgi-bin/message/send?access_token=%2A%2A%2A&debug=1",
		},
		{
			name: "dingtalk session webhook",
			in:   "https://oapi.dingtalk.com/robot/sendBySession?session=placeholder-credential",
			want: "https://oapi.dingtalk.com/robot/sendBySession?session=%2A%2A%2A",
		},
		{
			name: "harmless query is untouched",
			in:   "https://example.com/path?page=2&q=hello",
			want: "https://example.com/path?page=2&q=hello",
		},
		{
			name: "no query",
			in:   "https://example.com/path",
			want: "https://example.com/path",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactURLQuery(tc.in); got != tc.want {
				t.Fatalf("RedactURLQuery(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	if got := RedactURLQuery("https://example.com/path?corpsecret=placeholder-credential"); strings.Contains(got, "placeholder-credential") {
		t.Fatalf("RedactURLQuery leaked the secret: %q", got)
	}
}

func TestRedactRequestErrorKeepsWrappingContext(t *testing.T) {
	inner := &url.Error{
		Op:  "Get",
		URL: "https://qyapi.weixin.qq.com/cgi-bin/gettoken?corpid=corp-1&corpsecret=placeholder-credential",
		Err: errors.New("dial refused"),
	}
	// Call sites redact the raw transport error, then wrap it; fmt.Errorf
	// renders its message immediately, so redacting after wrapping cannot
	// rewrite the outer text.
	err := fmt.Errorf("request access token: %w", RedactRequestError(inner))

	if !strings.Contains(err.Error(), "request access token:") {
		t.Fatalf("wrapping context was lost: %v", err)
	}
	if strings.Contains(err.Error(), "placeholder-credential") {
		t.Fatalf("error leaked the query secret: %v", err)
	}
	var uerr *url.Error
	if !errors.As(err, &uerr) {
		t.Fatalf("error no longer unwraps to *url.Error: %v", err)
	}
}

func TestRedactRequestErrorPassesThroughOtherErrors(t *testing.T) {
	err := errors.New("plain failure")
	if got := RedactRequestError(err); got != err {
		t.Fatalf("RedactRequestError(%v) = %v, want the same error", err, got)
	}
}

func TestSummarizeUpstreamBodyKeepsOnlyErrcodeAndMessage(t *testing.T) {
	body := []byte(`{"errcode":40013,"errmsg":"invalid corpid","request":{"corpsecret":"placeholder-credential","debug":"placeholder-credential"}}`)
	got := SummarizeUpstreamBody(body)
	if strings.Contains(got, "placeholder-credential") {
		t.Fatalf("summary leaked the raw body: %q", got)
	}
	if !strings.Contains(got, "errcode=40013") || !strings.Contains(got, "invalid corpid") {
		t.Fatalf("summary lost errcode/errmsg: %q", got)
	}
	if !strings.Contains(got, "body_len=") {
		t.Fatalf("summary lost the body length: %q", got)
	}
}

func TestSummarizeUpstreamBodyDingTalkShape(t *testing.T) {
	body := []byte(`{"code":"InvalidAuthentication","message":"bad credentials","appSecret":"placeholder-credential"}`)
	got := SummarizeUpstreamBody(body)
	if strings.Contains(got, "placeholder-credential") {
		t.Fatalf("summary leaked the raw body: %q", got)
	}
	if !strings.Contains(got, "InvalidAuthentication") || !strings.Contains(got, "bad credentials") {
		t.Fatalf("summary lost code/message: %q", got)
	}
}

func TestSummarizeUpstreamBodyNonJSONKeepsLengthOnly(t *testing.T) {
	got := SummarizeUpstreamBody([]byte("<html>proxy error placeholder-credential</html>"))
	if strings.Contains(got, "placeholder-credential") || strings.Contains(got, "<html>") {
		t.Fatalf("summary leaked a non-JSON body: %q", got)
	}
	if !strings.Contains(got, "body_len=") {
		t.Fatalf("summary lost the body length: %q", got)
	}
}

// Presigned download URLs carry the HMAC signature and its expiry in the
// query string; both must be masked before the access logger copies the URL.
func TestSanitizeQueryRedactsPresignedParameters(t *testing.T) {
	got := SanitizeQuery("file_path=local%3A%2F%2F1%2Fa.png&tenant_id=1&expires=1700000000&sig=deadbeef01&signature=deadbeef02")
	for _, leaked := range []string{"deadbeef01", "deadbeef02", "1700000000"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("SanitizeQuery() leaked %q: %q", leaked, got)
		}
	}
	if !strings.Contains(got, "file_path=") || !strings.Contains(got, "tenant_id=1") {
		t.Fatalf("SanitizeQuery() dropped non-sensitive parameters: %q", got)
	}
	if !strings.Contains(got, "sig=%2A%2A%2A") || !strings.Contains(got, "signature=%2A%2A%2A") {
		t.Fatalf("SanitizeQuery() did not mask sig/signature: %q", got)
	}
}

// The admin and member list endpoints search users by mailbox: the q value
// is an account address, which is personal data and an enumeration oracle.
// A parameter whose value is an address is masked whatever its name, while
// ordinary search terms stay readable so the log still explains the request.
func TestSanitizeQueryRedactsAccountAddresses(t *testing.T) {
	got := SanitizeQuery("q=alice%40example.com&page=2")
	if strings.Contains(got, "alice@example.com") || strings.Contains(got, "alice%40example.com") {
		t.Fatalf("SanitizeQuery() leaked the address: %q", got)
	}
	if !strings.Contains(got, "q=%2A%2A%2A") || !strings.Contains(got, "page=2") {
		t.Fatalf("SanitizeQuery() lost the mask or the other parameters: %q", got)
	}

	// A display-name form and a comma separated recipient list are addresses
	// too; a plain username search is not. A quoted display name may itself
	// contain a comma (RFC 5322 quoted-string), so the value has to be parsed
	// as a whole before any comma list handling.
	for _, raw := range []string{
		"q=Alice+%3Calice%40example.com%3E",
		"to=alice%40example.com%2Cbob%40example.com",
		"q=%22Doe%2C+Alice%22+%3Calice%40example.com%3E",
		"q=Doe%2C+Alice+%3Calice%40example.com%3E",
	} {
		if out := SanitizeQuery(raw); strings.Contains(out, "example.com") {
			t.Fatalf("SanitizeQuery(%q) leaked the address: %q", raw, out)
		}
	}
	if out := SanitizeQuery("q=alice&role=editor"); !strings.Contains(out, "q=alice") {
		t.Fatalf("SanitizeQuery() masked a plain username: %q", out)
	}
	// Ordinary text with a comma is not an address and stays readable.
	if out := SanitizeQuery("q=hello%2C+world&role=editor"); !strings.Contains(out, "q=hello%2C+world") {
		t.Fatalf("SanitizeQuery() masked a plain search phrase: %q", out)
	}
}
