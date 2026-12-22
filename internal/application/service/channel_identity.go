package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/infrastructure/wecomcontact"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

// Reasons returned for channel sessions whose sender name is unavailable.
const (
	IdentityReasonNotConfigured  = "not_configured"
	IdentityReasonUnsupported    = "unsupported_platform"
	IdentityReasonLookupFailed   = "lookup_failed"
	IdentityReasonSessionMissing = "session_not_found"
)

// ChannelIdentity is the sender annotation for one channel session.
type ChannelIdentity struct {
	DisplayName string `json:"display_name"`
	Resolved    bool   `json:"resolved"`
	Reason      string `json:"reason,omitempty"`
	// Source marks where the name came from: "label" for an operator-assigned
	// remark, empty for the WeCom directory lookup.
	Source string `json:"source,omitempty"`
}

// IdentitySourceLabel is set on identities resolved from an operator remark.
const IdentitySourceLabel = "label"

// Label validation bounds. The column stores 128 bytes; 64 runes keeps CJK
// remarks comfortably inside it.
const maxChannelLabelRunes = 64

var (
	// ErrChannelSessionNotFound is returned when the requested session does not exist.
	ErrChannelSessionNotFound = errors.New("channel session not found")
	// ErrChannelLabelUnsupported is returned when a session has no IM channel identity.
	ErrChannelLabelUnsupported = errors.New("session has no resolvable channel identity")
	// ErrChannelLabelInvalidName is returned when a remark is empty or too long.
	ErrChannelLabelInvalidName = errors.New("display name must be 1-64 visible characters")
)

type channelSessionReader interface {
	GetSession(ctx context.Context, id string) (*types.Session, error)
	// GetChannelSender reads the sender from the im_channel_sessions mapping;
	// sessions.user_id is empty for IM-origin rows.
	GetChannelSender(ctx context.Context, sessionID string) (platform, senderID string, err error)
}

type channelSettingReader interface {
	GetString(ctx context.Context, key string, envName string, def string) string
	GetInt(ctx context.Context, key string, envName string, def int64) int64
}

type channelContactResolver interface {
	Resolve(ctx context.Context, cfg wecomcontact.Config, openUserIDs []string,
	) (map[string]wecomcontact.Identity, error)
}

// ChannelIdentityService resolves the WeCom identities behind IM sessions so
// the console can show member names instead of encrypted open_userid values.
// It only uses the Contacts API; the messages themselves already live in
// WeKnora's own session tables.
type ChannelIdentityService struct {
	sessions channelSessionReader
	settings channelSettingReader
	resolver channelContactResolver
	labels   interfaces.IMContactLabelRepository
}

// NewChannelIdentityService wires the service with the application's session
// and settings services.
func NewChannelIdentityService(
	sessions interfaces.SessionService,
	settings interfaces.SystemSettingService,
	resolver *wecomcontact.Resolver,
	labels interfaces.IMContactLabelRepository,
) *ChannelIdentityService {
	return &ChannelIdentityService{
		sessions: sessions, settings: settings, resolver: resolver, labels: labels,
	}
}

// ResolveSessionIdentities annotates up to maxIdentityLookup sessions. Failures
// that only affect display (missing config, upstream error) are reported per
// session instead of failing the whole request. Operator remarks win over the
// directory lookup and work even when the directory is not configured.
func (s *ChannelIdentityService) ResolveSessionIdentities(
	ctx context.Context, sessionIDs []string,
) map[string]ChannelIdentity {
	out := make(map[string]ChannelIdentity, len(sessionIDs))
	if s == nil || s.sessions == nil {
		return out
	}

	// openUserID -> session ids that reference it (a person may own several
	// sessions on the same page).
	byOpenUserID := make(map[string][]string, len(sessionIDs))
	for _, id := range sessionIDs {
		session, err := s.sessions.GetSession(ctx, id)
		if err != nil || session == nil {
			out[id] = ChannelIdentity{Reason: IdentityReasonSessionMissing}
			continue
		}
		platform, senderID, err := s.sessions.GetChannelSender(ctx, id)
		if err != nil || platform != "wecom" || strings.TrimSpace(senderID) == "" {
			out[id] = ChannelIdentity{Reason: IdentityReasonUnsupported}
			continue
		}
		byOpenUserID[senderID] = append(byOpenUserID[senderID], id)
	}
	if len(byOpenUserID) == 0 {
		return out
	}

	// Operator remarks override everything and do not need the directory app.
	s.applyLabels(ctx, byOpenUserID, out)
	if len(byOpenUserID) == 0 {
		return out
	}

	cfg, configured := s.contactConfig(ctx)
	if !configured {
		for _, ids := range byOpenUserID {
			for _, id := range ids {
				out[id] = ChannelIdentity{Reason: IdentityReasonNotConfigured}
			}
		}
		return out
	}

	openUserIDs := make([]string, 0, len(byOpenUserID))
	for openUserID := range byOpenUserID {
		openUserIDs = append(openUserIDs, openUserID)
	}
	identities, err := s.resolver.Resolve(ctx, cfg, openUserIDs)
	if err != nil {
		logger.Warnf(ctx, "[channel-identities] contact lookup failed: %v", err)
		for _, ids := range byOpenUserID {
			for _, id := range ids {
				out[id] = ChannelIdentity{Reason: IdentityReasonLookupFailed}
			}
		}
		return out
	}
	for openUserID, ids := range byOpenUserID {
		identity := identities[openUserID]
		for _, id := range ids {
			out[id] = ChannelIdentity{
				DisplayName: identity.DisplayName(),
				Resolved:    identity.Resolved,
				Reason:      identity.Reason,
			}
		}
	}
	return out
}

// applyLabels fills identities from operator remarks and removes labeled
// openUserIDs from pending so the directory lookup skips them.
func (s *ChannelIdentityService) applyLabels(
	ctx context.Context, pending map[string][]string, out map[string]ChannelIdentity,
) {
	if s.labels == nil {
		return
	}
	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok || tenantID == 0 {
		return
	}
	hashes := make([]string, 0, len(pending))
	byHash := make(map[string][]string, len(pending))
	for openUserID := range pending {
		hash := types.IMContactIdentityHash("wecom", openUserID)
		hashes = append(hashes, hash)
		byHash[hash] = append(byHash[hash], openUserID)
	}
	labels, err := s.labels.ListByHashes(ctx, tenantID, "wecom", hashes)
	if err != nil {
		// Labels are an overlay; a lookup failure must not break identity
		// resolution, so fall through to the directory path.
		logger.Warnf(ctx, "[channel-identities] label lookup failed: %v", err)
		return
	}
	for hash, openUserIDs := range byHash {
		label, ok := labels[hash]
		if !ok || label == nil || strings.TrimSpace(label.DisplayName) == "" {
			continue
		}
		for _, openUserID := range openUserIDs {
			for _, id := range pending[openUserID] {
				out[id] = ChannelIdentity{
					DisplayName: label.DisplayName,
					Resolved:    true,
					Source:      IdentitySourceLabel,
				}
			}
			delete(pending, openUserID)
		}
	}
}

// SessionExists reports whether sessionID is a WeCom channel session in the
// caller's workspace. The console uses it before recording export audit rows;
// a plain web session or another IM platform must not be audited as a channel
// session export.
func (s *ChannelIdentityService) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	if s == nil || s.sessions == nil || strings.TrimSpace(sessionID) == "" {
		return false, nil
	}
	session, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, apperrors.ErrSessionNotFound) {
			return false, nil
		}
		return false, err
	}
	if session == nil {
		return false, nil
	}
	platform, _, err := s.sessions.GetChannelSender(ctx, sessionID)
	if err != nil {
		if errors.Is(err, apperrors.ErrSessionNotFound) {
			return false, nil
		}
		return false, err
	}
	return platform == "wecom", nil
}

// SetLabel stores an operator remark for the sender of sessionID and returns
// the resulting identity. updatedBy is recorded for accountability only.
func (s *ChannelIdentityService) SetLabel(
	ctx context.Context, sessionID, displayName, updatedBy string,
) (*ChannelIdentity, error) {
	hash, tenantID, err := s.labelTarget(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	name, err := validateChannelLabelName(displayName)
	if err != nil {
		return nil, err
	}
	if s.labels == nil {
		return nil, errors.New("contact labels are not configured")
	}
	label := &types.IMContactLabel{
		TenantID:     tenantID,
		Platform:     "wecom",
		IdentityHash: hash,
		DisplayName:  name,
		UpdatedBy:    updatedBy,
	}
	if err := s.labels.Upsert(ctx, label); err != nil {
		return nil, err
	}
	return &ChannelIdentity{
		DisplayName: name,
		Resolved:    true,
		Source:      IdentitySourceLabel,
	}, nil
}

// ClearLabel removes the operator remark for the sender of sessionID. The
// boolean reports whether a row existed.
func (s *ChannelIdentityService) ClearLabel(ctx context.Context, sessionID string) (bool, error) {
	hash, tenantID, err := s.labelTarget(ctx, sessionID)
	if err != nil {
		return false, err
	}
	if s.labels == nil {
		return false, nil
	}
	removed, err := s.labels.Delete(ctx, tenantID, "wecom", hash)
	if err != nil {
		return false, err
	}
	return removed > 0, nil
}

func (s *ChannelIdentityService) labelTarget(
	ctx context.Context, sessionID string,
) (hash string, tenantID uint64, err error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", 0, errors.New("session id is required")
	}
	session, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, apperrors.ErrSessionNotFound) {
			return "", 0, ErrChannelSessionNotFound
		}
		return "", 0, err
	}
	if session == nil {
		return "", 0, ErrChannelSessionNotFound
	}
	platform, senderID, err := s.sessions.GetChannelSender(ctx, sessionID)
	if err != nil {
		if errors.Is(err, apperrors.ErrSessionNotFound) {
			return "", 0, ErrChannelLabelUnsupported
		}
		return "", 0, err
	}
	if platform != "wecom" || strings.TrimSpace(senderID) == "" {
		return "", 0, ErrChannelLabelUnsupported
	}
	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok || tenantID == 0 {
		return "", 0, errors.New("tenant is required")
	}
	return types.IMContactIdentityHash("wecom", senderID), tenantID, nil
}

func validateChannelLabelName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxChannelLabelRunes {
		return "", ErrChannelLabelInvalidName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrChannelLabelInvalidName
		}
	}
	return name, nil
}

// contactConfig prefers the dedicated contact settings and falls back to the
// WeCom mail app, which in most deployments is the same self-built app.
func (s *ChannelIdentityService) contactConfig(ctx context.Context) (wecomcontact.Config, bool) {
	if s.settings == nil {
		return wecomcontact.Config{}, false
	}
	corpID := strings.TrimSpace(s.settings.GetString(
		ctx, "wecom.contact.corp_id", "WECOM_CONTACT_CORP_ID", ""))
	secret := strings.TrimSpace(s.settings.GetString(
		ctx, "wecom.contact.secret", "WECOM_CONTACT_SECRET", ""))
	if corpID == "" || secret == "" {
		corpID = strings.TrimSpace(s.settings.GetString(
			ctx, "mail.wecom.corp_id", "WEKNORA_WECOM_CORP_ID", ""))
		secret = strings.TrimSpace(s.settings.GetString(
			ctx, "mail.wecom.agent_secret", "WEKNORA_WECOM_AGENT_SECRET", ""))
	}
	if corpID == "" || secret == "" {
		return wecomcontact.Config{}, false
	}
	if plain, ok := utils.DecryptStoredSecretLenient(secret); ok && plain != "" {
		secret = plain
	}

	timeout := s.settings.GetInt(
		ctx, "wecom.contact.timeout_seconds", "WECOM_CONTACT_TIMEOUT_SECONDS", 10)
	if timeout <= 0 || timeout > 60 {
		timeout = 10
	}
	return wecomcontact.Config{
		CorpID:  corpID,
		Secret:  secret,
		Timeout: time.Duration(timeout) * time.Second,
	}, true
}
