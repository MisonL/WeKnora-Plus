package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// fakeResetRepo is an in-memory PasswordResetRepository.
type fakeResetRepo struct {
	mu   sync.Mutex
	rows map[string]*types.PasswordResetToken // by ID
}

func newFakeResetRepo() *fakeResetRepo {
	return &fakeResetRepo{rows: make(map[string]*types.PasswordResetToken)}
}

// ReplaceForUser mirrors the transactional replace: retire then insert
// under one lock.
func (r *fakeResetRepo) ReplaceForUser(_ context.Context, token *types.PasswordResetToken) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.UserID == token.UserID && row.ConsumedAt == nil {
			consumed := token.CreatedAt
			row.ConsumedAt = &consumed
		}
	}
	cp := *token
	r.rows[token.ID] = &cp
	return nil
}

func (r *fakeResetRepo) GetByHash(_ context.Context, hash string) (*types.PasswordResetToken, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.TokenHash == hash {
			cp := *row
			return &cp, nil
		}
	}
	return nil, repository.ErrPasswordResetTokenNotFound
}

func (r *fakeResetRepo) ConsumeIfActive(_ context.Context, id string, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[id]
	if !ok || row.ConsumedAt != nil || !at.Before(row.ExpiresAt) {
		return false, nil
	}
	consumed := at
	row.ConsumedAt = &consumed
	return true, nil
}

func (r *fakeResetRepo) DeleteExpired(_ context.Context, before time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, row := range r.rows {
		if row.ExpiresAt.Before(before) {
			delete(r.rows, id)
		}
	}
	return nil
}

func (r *fakeResetRepo) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rows)
}

func (r *fakeResetRepo) only() *types.PasswordResetToken {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		cp := *row
		return &cp
	}
	return nil
}

// fakeResetUserSvc resolves users by email and records password resets.
type fakeResetUserSvc struct {
	interfaces.UserService
	user     *types.User
	lookupOk bool
	resets   []string // user IDs
	adminErr error
}

func (s *fakeResetUserSvc) GetUserByEmail(_ context.Context, email string) (*types.User, error) {
	// Exact match, like the repository: registration preserves case and
	// login matches as typed.
	if !s.lookupOk || s.user == nil || s.user.Email != email {
		return nil, repository.ErrUserNotFound
	}
	return s.user, nil
}

func (s *fakeResetUserSvc) AdminResetPassword(_ context.Context, userID, _ string) error {
	s.resets = append(s.resets, userID)
	return s.adminErr
}

// fakeResetMailSvc records enqueued messages.
type fakeResetMailSvc struct {
	interfaces.MailService
	msgs       []interfaces.MailMessage
	enqueueErr error
}

func (s *fakeResetMailSvc) EnqueueAsync(_ context.Context, msg interfaces.MailMessage) error {
	if s.enqueueErr != nil {
		return s.enqueueErr
	}
	s.msgs = append(s.msgs, msg)
	return nil
}

// fakeResetSettings answers mail.enabled and mail.locale.
type fakeResetSettings struct {
	interfaces.SystemSettingService
	mailEnabled bool
	locale      string
}

func (s *fakeResetSettings) GetBool(_ context.Context, key, _ string, _ bool) bool {
	return key == "mail.enabled" && s.mailEnabled
}

func (s *fakeResetSettings) GetString(_ context.Context, key, _ string, def string) string {
	if key == "mail.locale" && s.locale != "" {
		return s.locale
	}
	return def
}

func newResetTestService(t *testing.T) (
	*passwordResetService, *fakeResetRepo, *fakeResetUserSvc, *fakeResetMailSvc, *fakeResetSettings,
) {
	t.Helper()
	repo := newFakeResetRepo()
	users := &fakeResetUserSvc{
		user:     &types.User{ID: "user-1", Email: "user@example.com"},
		lookupOk: true,
	}
	mailSvc := &fakeResetMailSvc{}
	settings := &fakeResetSettings{mailEnabled: true}
	svc := NewPasswordResetService(repo, users, mailSvc, settings, nil).(*passwordResetService)
	return svc, repo, users, mailSvc, settings
}

func TestRequestResetSendsLinkForKnownEmail(t *testing.T) {
	svc, repo, _, mailSvc, _ := newResetTestService(t)
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com/"); err != nil {
		t.Fatalf("RequestReset: %v", err)
	}
	if len(mailSvc.msgs) != 1 {
		t.Fatalf("enqueued messages: %d", len(mailSvc.msgs))
	}
	msg := mailSvc.msgs[0]
	if msg.To != "user@example.com" || msg.Template != "password_reset" {
		t.Fatalf("unexpected message: %+v", msg)
	}
	if msg.Locale != "zh" {
		t.Fatalf("default mail locale: %q", msg.Locale)
	}
	url := msg.Vars["ResetURL"]
	if !strings.HasPrefix(url, "https://nora.example.com/reset-password?token=") {
		t.Fatalf("reset URL: %q", url)
	}
	if msg.Vars["ExpiresMinutes"] != "30" {
		t.Fatalf("expiry minutes: %q", msg.Vars["ExpiresMinutes"])
	}
	row := repo.only()
	if row == nil {
		t.Fatal("no token row persisted")
	}
	plain := strings.TrimPrefix(url, "https://nora.example.com/reset-password?token=")
	if row.TokenHash != hashResetToken(plain) {
		t.Fatal("stored hash does not match the emailed token")
	}
	if hashResetToken(plain) == plain {
		t.Fatal("token must not be stored in plaintext")
	}
}

func TestRequestResetUsesConfiguredMailLocale(t *testing.T) {
	svc, _, _, mailSvc, settings := newResetTestService(t)
	settings.locale = "en"

	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatalf("RequestReset: %v", err)
	}
	if len(mailSvc.msgs) != 1 || mailSvc.msgs[0].Locale != "en" {
		t.Fatalf("configured mail locale must reach the queued message: %+v", mailSvc.msgs)
	}
}

func TestRequestResetSilentForUnknownEmail(t *testing.T) {
	svc, repo, _, mailSvc, _ := newResetTestService(t)

	if err := svc.RequestReset(context.Background(), "nobody@example.com", "https://nora.example.com"); err != nil {
		t.Fatalf("unknown email must be a silent no-op, got %v", err)
	}
	if len(mailSvc.msgs) != 0 || repo.count() != 0 {
		t.Fatalf("unknown email must not send or persist: msgs=%d rows=%d", len(mailSvc.msgs), repo.count())
	}
}

func TestRequestResetSkipsWhenMailDisabled(t *testing.T) {
	svc, repo, _, mailSvc, settings := newResetTestService(t)
	settings.mailEnabled = false

	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatalf("RequestReset: %v", err)
	}
	if len(mailSvc.msgs) != 0 || repo.count() != 0 {
		t.Fatalf("disabled mail must not send or persist: msgs=%d rows=%d", len(mailSvc.msgs), repo.count())
	}
}

func TestRequestResetSkipsWithoutAbsoluteBaseURL(t *testing.T) {
	svc, repo, _, mailSvc, _ := newResetTestService(t)

	if err := svc.RequestReset(context.Background(), "user@example.com", "/relative"); err != nil {
		t.Fatalf("RequestReset: %v", err)
	}
	if len(mailSvc.msgs) != 0 || repo.count() != 0 {
		t.Fatalf("a relative base URL must not send or persist: msgs=%d rows=%d", len(mailSvc.msgs), repo.count())
	}
}

func TestRequestResetSkipsNonHTTPScheme(t *testing.T) {
	svc, repo, _, mailSvc, _ := newResetTestService(t)

	if err := svc.RequestReset(context.Background(), "user@example.com", "ftp://portal.example.com"); err != nil {
		t.Fatalf("RequestReset: %v", err)
	}
	if len(mailSvc.msgs) != 0 || repo.count() != 0 {
		t.Fatalf("a non-web scheme must not send or persist: msgs=%d rows=%d", len(mailSvc.msgs), repo.count())
	}
}

func TestRequestResetCapsPerAddress(t *testing.T) {
	svc, _, _, mailSvc, _ := newResetTestService(t)

	for i := 0; i < passwordResetEmailCap+2; i++ {
		if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
			t.Fatalf("RequestReset %d: %v", i, err)
		}
	}
	if len(mailSvc.msgs) != passwordResetEmailCap {
		t.Fatalf("expected %d mails under the cap, got %d", passwordResetEmailCap, len(mailSvc.msgs))
	}
}

func TestRequestResetRetiresOlderTokens(t *testing.T) {
	svc, repo, _, _, _ := newResetTestService(t)

	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	first := repo.only()

	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	// The old row must be consumed; only the newest stays active.
	repo.mu.Lock()
	active := 0
	for _, row := range repo.rows {
		if row.ConsumedAt == nil {
			active++
		}
	}
	repo.mu.Unlock()
	if active != 1 {
		t.Fatalf("expected exactly one active token after re-request, got %d", active)
	}
	if first.ConsumedAt != nil {
		t.Fatal("the first token was already consumed before the re-request")
	}
}

func TestResetPasswordConsumesTokenOnce(t *testing.T) {
	svc, _, users, mailSvc, _ := newResetTestService(t)
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	plain := strings.TrimPrefix(
		mailSvc.msgs[0].Vars["ResetURL"], "https://nora.example.com/reset-password?token=")

	if err := svc.ResetPassword(context.Background(), plain, "NewSecure9"); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}
	if len(users.resets) != 1 || users.resets[0] != "user-1" {
		t.Fatalf("admin reset calls: %v", users.resets)
	}
	// Second redemption must fail: single use.
	if err := svc.ResetPassword(context.Background(), plain, "Another9Pass"); !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("second use must be rejected, got %v", err)
	}
	if len(users.resets) != 1 {
		t.Fatalf("a consumed token must not reset again: %v", users.resets)
	}
}

func TestResetPasswordRejectsExpiredAndUnknownTokens(t *testing.T) {
	svc, _, users, mailSvc, _ := newResetTestService(t)
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	plain := strings.TrimPrefix(
		mailSvc.msgs[0].Vars["ResetURL"], "https://nora.example.com/reset-password?token=")

	err := svc.ResetPassword(context.Background(), "not-a-real-token", "NewSecure9")
	if !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("unknown token: %v", err)
	}
	// Expire the stored row.
	svc.now = func() time.Time { return time.Now().Add(passwordResetTTL + time.Minute) }
	if err := svc.ResetPassword(context.Background(), plain, "NewSecure9"); !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("expired token: %v", err)
	}
	if len(users.resets) != 0 {
		t.Fatalf("no reset may go through: %v", users.resets)
	}
}

func TestResetPasswordWeakPasswordDoesNotConsumeToken(t *testing.T) {
	svc, _, users, mailSvc, _ := newResetTestService(t)
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	plain := strings.TrimPrefix(
		mailSvc.msgs[0].Vars["ResetURL"], "https://nora.example.com/reset-password?token=")

	err := svc.ResetPassword(context.Background(), plain, "short")
	if !IsPasswordPolicyError(err) {
		t.Fatalf("weak password must surface the policy error, got %v", err)
	}
	if len(users.resets) != 0 {
		t.Fatal("weak password must not reset the account")
	}
	// The still-valid link works with a compliant password.
	if err := svc.ResetPassword(context.Background(), plain, "NewSecure9"); err != nil {
		t.Fatalf("token was burned by the policy failure: %v", err)
	}
	if len(users.resets) != 1 {
		t.Fatalf("expected one completed reset, got %v", users.resets)
	}
}

// A flood of unregistered addresses must not occupy the per-address
// limiter: the cap exists for real accounts, and the anonymous volume is
// already bounded by the shared per-IP bucket on the route.
func TestRequestResetUnknownAddressesDoNotFillLimiter(t *testing.T) {
	svc, _, _, mailSvc, _ := newResetTestService(t)

	for i := 0; i < passwordResetWindowCap+50; i++ {
		email := fmt.Sprintf("nobody-%d@example.com", i)
		if err := svc.RequestReset(context.Background(), email, "https://nora.example.com"); err != nil {
			t.Fatalf("unknown address %d: %v", i, err)
		}
	}
	svc.mu.Lock()
	windows := len(svc.windows)
	svc.mu.Unlock()
	if windows != 0 {
		t.Fatalf("unknown addresses must not consume limiter slots, map holds %d", windows)
	}
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	if len(mailSvc.msgs) != 1 {
		t.Fatalf("a registered address must still be served after the flood, got %d mails", len(mailSvc.msgs))
	}
}

// The account lookup uses the same identity rule as login: the stored
// address as typed. A case variant is a different login identity, so it
// must be treated as unknown here too.
func TestRequestResetMatchesEmailLikeLogin(t *testing.T) {
	svc, _, users, mailSvc, _ := newResetTestService(t)
	users.user.Email = "User@Example.com"

	if err := svc.RequestReset(context.Background(), "User@Example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	if len(mailSvc.msgs) != 1 {
		t.Fatalf("the stored address must resolve: %d mails", len(mailSvc.msgs))
	}
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	if len(mailSvc.msgs) != 1 {
		t.Fatal("a case variant must not match a mixed-case account")
	}
}

// A link whose mail never reached the queue must not stay usable.
func TestRequestResetEnqueueFailureRetiresToken(t *testing.T) {
	svc, repo, _, mailSvc, _ := newResetTestService(t)
	mailSvc.enqueueErr = errors.New("redis down")

	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatalf("enqueue failure stays silent: %v", err)
	}
	row := repo.only()
	if row == nil {
		t.Fatal("the token row should exist (retired, not deleted)")
	}
	if row.ConsumedAt == nil {
		t.Fatal("an undeliverable reset link must be retired")
	}
}

// A rune-length-compliant but bcrypt-oversized password (>72 bytes) must
// be rejected by the shared policy BEFORE the token is consumed.
func TestResetPasswordOversizedPasswordDoesNotConsumeToken(t *testing.T) {
	svc, _, users, mailSvc, _ := newResetTestService(t)
	if err := svc.RequestReset(context.Background(), "user@example.com", "https://nora.example.com"); err != nil {
		t.Fatal(err)
	}
	plain := strings.TrimPrefix(
		mailSvc.msgs[0].Vars["ResetURL"], "https://nora.example.com/reset-password?token=")

	// "Aa1" satisfies the letter/digit rules; 24 CJK chars push the
	// password to 75 bytes, past bcrypt's 72-byte limit, while staying
	// within the 32-rune policy ceiling. Only the byte cap can reject it.
	oversized := "Aa1" + strings.Repeat("密", 24)
	err := svc.ResetPassword(context.Background(), plain, oversized)
	if !IsPasswordPolicyError(err) {
		t.Fatalf("oversized password must surface the policy error, got %v", err)
	}
	if len(users.resets) != 0 {
		t.Fatal("oversized password must not reset the account")
	}
	// The link survives the rejected attempt.
	if err := svc.ResetPassword(context.Background(), plain, "NewSecure9"); err != nil {
		t.Fatalf("token was burned by the oversized-password rejection: %v", err)
	}
	if len(users.resets) != 1 {
		t.Fatalf("expected one completed reset, got %v", users.resets)
	}
}
