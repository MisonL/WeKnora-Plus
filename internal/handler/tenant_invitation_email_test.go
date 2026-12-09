package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	sent []interfaces.MailMessage
	err  error
}

func (s *inviteMailSvc) EnqueueAsync(_ context.Context, msg interfaces.MailMessage) error {
	s.sent = append(s.sent, msg)
	return s.err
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
		tenantService: &inviteTenantSvc{name: "测试空间"},
		memberService: &autoAcceptMemberSvc{},
		mailSvc:       mailSvc,
	}
	return h, mail
}

func TestCreateInvitationSendsEmail(t *testing.T) {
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
	if len(mail.sent) != 1 {
		t.Fatalf("enqueued messages: %d", len(mail.sent))
	}
	msg := mail.sent[0]
	if msg.To != "invitee@example.com" {
		t.Fatalf("recipient: %q", msg.To)
	}
	if msg.Template != mailer.TemplateInvitation {
		t.Fatalf("template: %q", msg.Template)
	}
	if msg.Vars["TenantName"] != "测试空间" || msg.Vars["InviterName"] != "Alice" {
		t.Fatalf("vars: %+v", msg.Vars)
	}
	if msg.Vars["InviteURL"] != "/login" {
		t.Fatalf("invite URL must be the login entry point, got %q", msg.Vars["InviteURL"])
	}
	if msg.Vars["ExpiresAt"] == "" {
		t.Fatal("expiry must be rendered into the template")
	}
	// The rendered template must not fail: required variables are present.
	if _, _, err := mailer.Render(msg.Template, msg.Locale, msg.Vars); err != nil {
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
