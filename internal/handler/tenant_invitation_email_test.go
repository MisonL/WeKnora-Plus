package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// inviteMailSvc records EnqueueAsync calls so the handler wiring can be
// asserted without a real queue or SMTP server.
type inviteMailSvc struct {
	interfaces.MailService
	mu   sync.Mutex
	sent []interfaces.MailMessage
	err  error
}

func (s *inviteMailSvc) EnqueueAsync(_ context.Context, msg interfaces.MailMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, msg)
	return s.err
}

// messages returns a snapshot; the enqueue now runs on a detached
// goroutine, so tests must not read the slice directly.
func (s *inviteMailSvc) messages() []interfaces.MailMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]interfaces.MailMessage(nil), s.sent...)
}

// waitSent blocks until want messages have been enqueued or two seconds
// pass. The invitation flow hands mail off to a goroutine, so the
// response no longer implies the enqueue has happened yet.
func (s *inviteMailSvc) waitSent(t *testing.T, want int) []interfaces.MailMessage {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		msgs := s.messages()
		if len(msgs) >= want {
			return msgs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d enqueued messages, got %d", want, len(msgs))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// inviteSettingsSvc controls mail.enabled (the pre-check),
// tenant.auto_accept_invitation (the branch that must never send mail),
// and mail.locale (the outbound template language).
type inviteSettingsSvc struct {
	interfaces.SystemSettingService
	mailEnabled bool
	autoAccept  bool
	locale      string
}

func (s *inviteSettingsSvc) GetBool(_ context.Context, key, _ string, _ bool) bool {
	if key == "mail.enabled" {
		return s.mailEnabled
	}
	if key == "tenant.auto_accept_invitation" {
		return s.autoAccept
	}
	return false
}

// GetString must exist on the stub: the handler calls it on the request
// path, and the embedded nil interface would otherwise panic.
func (s *inviteSettingsSvc) GetString(_ context.Context, key, _ string, fallback string) string {
	if key == "mail.locale" {
		if s.locale != "" {
			return s.locale
		}
		return "zh"
	}
	return fallback
}

// inviteUserSvc resolves the invitee by email and the inviter by id.
type inviteUserSvc struct {
	interfaces.UserService
	invitee *types.User
	inviter *types.User
}

func (s *inviteUserSvc) GetUserByEmail(_ context.Context, _ string) (*types.User, error) {
	return s.invitee, nil
}

func (s *inviteUserSvc) GetUserByID(_ context.Context, _ string) (*types.User, error) {
	return s.inviter, nil
}

// The auto-accept branch adopts the invited tenant for a tenantless
// invitee; the fake must absorb that write instead of panicking on the
// embedded nil interface.
func (s *inviteUserSvc) SetUserTenantID(_ context.Context, _ string, _ uint64) error {
	return nil
}

// inviteTenantSvc hydrates the tenant name for the template variables.
type inviteTenantSvc struct {
	interfaces.TenantService
	name string
}

func (s *inviteTenantSvc) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, Name: s.name}, nil
}

// inviteCreatingSvc returns a fixed pending invitation from Create.
type inviteCreatingSvc struct {
	interfaces.TenantInvitationService
	inv *types.TenantInvitation
}

func (s *inviteCreatingSvc) MarkPendingAcceptedIfExists(context.Context, uint64, string) error {
	return nil
}

func (s *inviteCreatingSvc) Create(
	_ context.Context, tenantID uint64, userID string,
	role types.TenantRole, _ *string, _ string,
) (*types.TenantInvitation, error) {
	inv := *s.inv
	inv.TenantID = tenantID
	inv.InviteeUserID = userID
	inv.Role = role
	return &inv, nil
}

func newInviteEmailRouter(h *TenantInvitationHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), types.UserIDContextKey, "admin-1"))
		c.Next()
	})
	r.POST("/tenants/:id/invitations", h.CreateInvitation)
	return r
}

func newInviteEmailHandler(mail *inviteMailSvc) (*TenantInvitationHandler, *inviteMailSvc) {
	// Passing a typed nil pointer into the interface field would defeat the
	// handler's nil guard (the interface value is non-nil). Use a true nil.
	var mailSvc interfaces.MailService
	if mail != nil {
		mailSvc = mail
	}
	h := &TenantInvitationHandler{
		invitationService: &inviteCreatingSvc{inv: &types.TenantInvitation{
			ID:            7,
			InviteeUserID: "invitee-1",
			Status:        types.TenantInvitationStatusPending,
			ExpiresAt:     time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
		}},
		userService: &inviteUserSvc{
			invitee: &types.User{ID: "invitee-1", Email: "invitee@example.com", Username: "Invitee"},
			inviter: &types.User{ID: "admin-1", Email: "admin@example.com", Username: "Alice"},
		},
		tenantService:    &inviteTenantSvc{name: "测试空间"},
		memberService:    &autoAcceptMemberSvc{},
		systemSettingSvc: &inviteSettingsSvc{mailEnabled: true},
		mailSvc:          mailSvc,
	}
	return h, mail
}

func TestCreateInvitationSendsEmail(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com/")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	msgs := mail.waitSent(t, 1)
	if len(msgs) != 1 {
		t.Fatalf("enqueued messages: %d", len(msgs))
	}
	msg := msgs[0]
	if msg.To != "invitee@example.com" {
		t.Fatalf("recipient: %q", msg.To)
	}
	if msg.Template != mailer.TemplateInvitation {
		t.Fatalf("template: %q", msg.Template)
	}
	if msg.Vars["TenantName"] != "测试空间" || msg.Vars["InviterName"] != "Alice" {
		t.Fatalf("vars: %+v", msg.Vars)
	}
	if msg.Vars["InviteURL"] != "https://nora.example.com/login" {
		t.Fatalf("invite URL must be an absolute login entry point, got %q", msg.Vars["InviteURL"])
	}
	if msg.Vars["ExpiresAt"] == "" {
		t.Fatal("expiry must be rendered into the template")
	}
	// The rendered template must not fail: required variables are present.
	if _, _, err := mailer.Render(msg.Template, msg.Locale, msg.Vars); err != nil {
		t.Fatalf("queued message must render: %v", err)
	}
	if msg.Locale != "zh" {
		t.Fatalf("default locale: %q, want zh", msg.Locale)
	}
}

// TestCreateInvitationEmailHonorsMailLocale proves the configured
// mail.locale reaches the queued message; a stub without GetString
// previously panicked inside the notify goroutine and silently dropped
// the enqueue.
func TestCreateInvitationEmailHonorsMailLocale(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com/")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	h.systemSettingSvc = &inviteSettingsSvc{mailEnabled: true, locale: "en"}
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	msgs := mail.waitSent(t, 1)
	if msgs[0].Locale != "en" {
		t.Fatalf("locale: %q, want en", msgs[0].Locale)
	}
	if _, _, err := mailer.Render(msgs[0].Template, msgs[0].Locale, msgs[0].Vars); err != nil {
		t.Fatalf("queued message must render: %v", err)
	}
}

func TestCreateInvitationSurvivesMailFailure(t *testing.T) {
	mail := &inviteMailSvc{err: errors.New("redis down")}
	h, _ := newInviteEmailHandler(mail)
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("a mail outage must not fail the invitation: %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCreateInvitationWithoutMailService(t *testing.T) {
	h, _ := newInviteEmailHandler(nil)
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d", rec.Code)
	}
}

func TestInvitationEmailSkipsWithoutAbsoluteBaseURL(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d", rec.Code)
	}
	if got := mail.messages(); len(got) != 0 {
		t.Fatalf("a relative /login must not be emailed: %+v", got)
	}
}

func TestInvitationEmailSkippedWhenMailDisabledOrAutoAccept(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")

	// mail.enabled=false: the pre-check must skip all hydration/enqueue.
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	h.systemSettingSvc = &inviteSettingsSvc{mailEnabled: false}
	router := newInviteEmailRouter(h)
	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if got := mail.messages(); len(got) != 0 {
		t.Fatalf("mail disabled but enqueued: %+v", got)
	}

	// auto-accept: the early-return branch must never enqueue.
	mail2 := &inviteMailSvc{}
	h2, _ := newInviteEmailHandler(mail2)
	h2.systemSettingSvc.(*inviteSettingsSvc).mailEnabled = true
	h2.systemSettingSvc.(*inviteSettingsSvc).autoAccept = true
	h2.memberService = &autoAcceptMemberSvc{}
	router2 := newInviteEmailRouter(h2)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	router2.ServeHTTP(rec2, req2)
	if got := mail2.messages(); len(got) != 0 {
		t.Fatalf("auto-accept path must not enqueue: %+v", got)
	}
}

func TestInvitationEmailFallsBackOnLookupFailures(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	h.tenantService = &failingInviteTenantSvc{}
	h.userService = &inviteUserSvc{invitee: &types.User{
		ID: "invitee-1", Email: "invitee@example.com", Username: "Invitee",
	}} // inviter lookup returns nil
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	msgs := mail.waitSent(t, 1)
	if len(msgs) != 1 {
		t.Fatalf("enqueued messages: %d", len(msgs))
	}
	if msgs[0].Vars["TenantName"] != "WeKnora-Plus" ||
		msgs[0].Vars["InviterName"] != "管理员" {
		t.Fatalf("neutral fallbacks missing: %+v", msgs[0].Vars)
	}
}

type failingInviteTenantSvc struct {
	interfaces.TenantService
}

func (failingInviteTenantSvc) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return nil, errors.New("tenant lookup down")
}

// slowInviteMailSvc models a stalled Redis: the enqueue call itself is
// slow, not failing. It must not sit on the invitation-create path.
type slowInviteMailSvc struct {
	inviteMailSvc
	delay time.Duration
}

func (s *slowInviteMailSvc) EnqueueAsync(ctx context.Context, msg interfaces.MailMessage) error {
	time.Sleep(s.delay)
	return s.inviteMailSvc.EnqueueAsync(ctx, msg)
}

// slowInviteTenantSvc models a slow tenant-name lookup, the other piece
// of the notification flow that used to run before the 201 was written.
type slowInviteTenantSvc struct {
	interfaces.TenantService
	delay time.Duration
	name  string
}

func (s *slowInviteTenantSvc) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	time.Sleep(s.delay)
	return &types.Tenant{ID: id, Name: s.name}, nil
}

func TestCreateInvitationDoesNotBlockOnMail(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	mail := &slowInviteMailSvc{delay: 500 * time.Millisecond}
	h, _ := newInviteEmailHandler(nil)
	h.mailSvc = mail
	h.tenantService = &slowInviteTenantSvc{delay: 500 * time.Millisecond, name: "测试空间"}
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	router.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	// Both fake delays are 500ms; the response must land well before
	// either of them could have finished inline.
	if elapsed > 250*time.Millisecond {
		t.Fatalf("201 must not wait for the notification flow; took %v", elapsed)
	}
	msgs := mail.waitSent(t, 1)
	if msgs[0].Vars["TenantName"] != "测试空间" {
		t.Fatalf("async hydration lost the tenant name: %+v", msgs[0].Vars)
	}
}

// panicInviteTenantSvc explodes inside the detached notification goroutine.
type panicInviteTenantSvc struct {
	interfaces.TenantService
}

func (panicInviteTenantSvc) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	panic("tenant lookup exploded")
}

// Without the goroutine-local recover, this panic aborts the whole process
// (the HTTP Recovery middleware cannot see a detached goroutine). The
// request itself must still complete with 201; the notification silently
// degrades to "not sent".
func TestInvitationEmailPanicInGoroutineDoesNotCrash(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	h.tenantService = panicInviteTenantSvc{}
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	// Let the panicking goroutine recover before the test ends.
	time.Sleep(100 * time.Millisecond)
	if got := mail.messages(); len(got) != 0 {
		t.Fatalf("a panicking notification must not enqueue: %+v", got)
	}
}

// Invitation mails triggered during a rehearsal carry the same visible test
// marker so an invitee is not surprised by a test notification.
func TestCreateInvitationMarksTestMail(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	mail := &inviteMailSvc{}
	h, _ := newInviteEmailHandler(mail)
	router := newInviteEmailRouter(h)

	body := []byte(`{"email":"invitee@example.com","role":"viewer"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/tenants/42/invitations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WeKnora-Mail-Test", "1")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	msgs := mail.waitSent(t, 1)
	if len(msgs) != 1 || !msgs[0].Test {
		t.Fatalf("the test marker must reach the queued message: %+v", msgs)
	}
}
