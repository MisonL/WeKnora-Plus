package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/infrastructure/wecomcontact"
	"github.com/Tencent/WeKnora/internal/types"
)

type fakeChannelSessions struct {
	sessions map[string]*types.Session
	senders  map[string]channelSender
	reads    int
}

type channelSender struct {
	platform string
	userID   string
}

func (f *fakeChannelSessions) GetSession(_ context.Context, id string) (*types.Session, error) {
	f.reads++
	if s, ok := f.sessions[id]; ok {
		return s, nil
	}
	return nil, apperrors.ErrSessionNotFound
}

// GetChannelSender mirrors im_channel_sessions. Existing fixtures that only set
// Session.IMPlatform/UserID keep working through the fallback.
func (f *fakeChannelSessions) GetChannelSender(_ context.Context, id string) (string, string, error) {
	if sender, ok := f.senders[id]; ok {
		return sender.platform, sender.userID, nil
	}
	if s, ok := f.sessions[id]; ok && s.IMPlatform != "" {
		return s.IMPlatform, s.UserID, nil
	}
	return "", "", apperrors.ErrSessionNotFound
}

type fakeChannelSettings struct {
	strings map[string]string
}

func (f *fakeChannelSettings) GetString(_ context.Context, key, _ string, def string) string {
	if v, ok := f.strings[key]; ok {
		return v
	}
	return def
}

func (f *fakeChannelSettings) GetInt(_ context.Context, key, _ string, def int64) int64 {
	if v, ok := f.strings[key]; ok {
		if v == "30" {
			return 30
		}
	}
	return def
}

type fakeContactResolver struct {
	got   []string
	reply map[string]wecomcontact.Identity
	err   error
}

func (f *fakeContactResolver) Resolve(
	_ context.Context, _ wecomcontact.Config, openUserIDs []string,
) (map[string]wecomcontact.Identity, error) {
	f.got = append([]string(nil), openUserIDs...)
	if f.err != nil {
		return nil, f.err
	}
	return f.reply, nil
}

func testIdentityService(
	sessions *fakeChannelSessions, settings *fakeChannelSettings, resolver *fakeContactResolver,
) *ChannelIdentityService {
	return &ChannelIdentityService{
		sessions: sessions,
		settings: settings,
		resolver: resolver,
	}
}

func TestResolveSessionIdentitiesMapsSessionsToNames(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
		"s2": {ID: "s2", IMPlatform: "wecom", UserID: "open-1"},
		"s3": {ID: "s3", IMPlatform: "wecom", UserID: "open-2"},
	}}
	resolver := &fakeContactResolver{reply: map[string]wecomcontact.Identity{
		"open-1": {Name: "张三", Alias: "三哥", Resolved: true},
		"open-2": {Name: "李四", Resolved: true},
	}}
	settings := &fakeChannelSettings{strings: map[string]string{
		"wecom.contact.corp_id": "corp",
		"wecom.contact.secret":  "secret",
	}}
	svc := testIdentityService(sessions, settings, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s1", "s2", "s3"})
	if len(got) != 3 {
		t.Fatalf("got %d entries, want 3", len(got))
	}
	if !got["s1"].Resolved || got["s1"].DisplayName != "张三（三哥）" {
		t.Fatalf("s1 = %#v", got["s1"])
	}
	if got["s2"].DisplayName != "张三（三哥）" {
		t.Fatalf("s2 should share open-1's name, got %#v", got["s2"])
	}
	if got["s3"].DisplayName != "李四" {
		t.Fatalf("s3 = %#v", got["s3"])
	}
	if len(resolver.got) != 2 {
		t.Fatalf("resolver received %d ids, want 2 (deduped)", len(resolver.got))
	}
}

func TestResolveSessionIdentitiesReadsSenderFromMapping(t *testing.T) {
	// IM sessions carry an empty sessions.user_id; the sender is only on the
	// im_channel_sessions mapping. Identity resolution must read it there.
	sessions := &fakeChannelSessions{
		sessions: map[string]*types.Session{"s1": {ID: "s1"}},
		senders:  map[string]channelSender{"s1": {platform: "wecom", userID: "open-1"}},
	}
	resolver := &fakeContactResolver{reply: map[string]wecomcontact.Identity{
		"open-1": {Name: "张三", Resolved: true},
	}}
	settings := &fakeChannelSettings{strings: map[string]string{
		"wecom.contact.corp_id": "corp",
		"wecom.contact.secret":  "secret",
	}}
	svc := testIdentityService(sessions, settings, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s1"})
	if got["s1"].DisplayName != "张三" || !got["s1"].Resolved {
		t.Fatalf("s1 = %#v, want mapping sender resolved", got["s1"])
	}
}

func TestSetLabelUsesMappingSenderWhenSessionOwnerIsEmpty(t *testing.T) {
	sessions := &fakeChannelSessions{
		sessions: map[string]*types.Session{"s1": {ID: "s1"}},
		senders:  map[string]channelSender{"s1": {platform: "wecom", userID: "open-1"}},
	}
	labels := &fakeLabelRepo{}
	svc := &ChannelIdentityService{sessions: sessions, labels: labels}

	if _, err := svc.SetLabel(tenantIdentityCtx(), "s1", "张三", "admin-1"); err != nil {
		t.Fatalf("SetLabel returned error: %v", err)
	}
	wantHash := types.IMContactIdentityHash("wecom", "open-1")
	if labels.upserted == nil || labels.upserted.IdentityHash != wantHash {
		t.Fatalf("upserted = %+v, want hash %s", labels.upserted, wantHash)
	}
}

func TestResolveSessionIdentitiesFallsBackToMailAppConfig(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
	}}
	resolver := &fakeContactResolver{reply: map[string]wecomcontact.Identity{
		"open-1": {Name: "张三", Resolved: true},
	}}
	settings := &fakeChannelSettings{strings: map[string]string{
		"mail.wecom.corp_id":      "corp",
		"mail.wecom.agent_secret": "secret",
	}}
	svc := testIdentityService(sessions, settings, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s1"})
	if !got["s1"].Resolved {
		t.Fatalf("expected fallback config to resolve: %#v", got["s1"])
	}
}

func TestResolveSessionIdentitiesReportsNotConfigured(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
	}}
	resolver := &fakeContactResolver{}
	svc := testIdentityService(sessions, &fakeChannelSettings{}, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s1"})
	if got["s1"].Resolved || got["s1"].Reason != IdentityReasonNotConfigured {
		t.Fatalf("expected not_configured, got %#v", got["s1"])
	}
	if resolver.got != nil {
		t.Fatal("resolver must not be called without config")
	}
}

func TestResolveSessionIdentitiesHandlesUnsupportedAndMissing(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s-web": {ID: "s-web", UserID: "user-1"},
		"s-imp": {ID: "s-imp", IMPlatform: "wecom", UserID: ""},
	}}
	settings := &fakeChannelSettings{strings: map[string]string{
		"wecom.contact.corp_id": "corp",
		"wecom.contact.secret":  "secret",
	}}
	resolver := &fakeContactResolver{reply: map[string]wecomcontact.Identity{}}
	svc := testIdentityService(sessions, settings, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s-web", "s-imp", "s-gone"})
	if got["s-web"].Reason != IdentityReasonUnsupported {
		t.Fatalf("web session = %#v", got["s-web"])
	}
	if got["s-imp"].Reason != IdentityReasonUnsupported {
		t.Fatalf("identityless session = %#v", got["s-imp"])
	}
	if got["s-gone"].Reason != IdentityReasonSessionMissing {
		t.Fatalf("missing session = %#v", got["s-gone"])
	}
	if resolver.got != nil {
		t.Fatal("resolver must not be called when nothing to resolve")
	}
}

func TestResolveSessionIdentitiesKeepsNameFailuresPerSession(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
	}}
	settings := &fakeChannelSettings{strings: map[string]string{
		"wecom.contact.corp_id": "corp",
		"wecom.contact.secret":  "secret",
	}}
	resolver := &fakeContactResolver{err: errors.New("upstream down")}
	svc := testIdentityService(sessions, settings, resolver)

	got := svc.ResolveSessionIdentities(context.Background(), []string{"s1"})
	if got["s1"].Reason != IdentityReasonLookupFailed {
		t.Fatalf("expected lookup_failed, got %#v", got["s1"])
	}
}

type fakeLabelRepo struct {
	rows     map[string]*types.IMContactLabel
	listErr  error
	upserted *types.IMContactLabel
	deleted  []string
}

func (f *fakeLabelRepo) ListByHashes(
	_ context.Context, tenantID uint64, platform string, hashes []string,
) (map[string]*types.IMContactLabel, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := map[string]*types.IMContactLabel{}
	for _, hash := range hashes {
		if row, ok := f.rows[hash]; ok && row.TenantID == tenantID && row.Platform == platform {
			out[hash] = row
		}
	}
	return out, nil
}

func (f *fakeLabelRepo) Upsert(_ context.Context, label *types.IMContactLabel) error {
	f.upserted = label
	if f.rows == nil {
		f.rows = map[string]*types.IMContactLabel{}
	}
	f.rows[label.IdentityHash] = label
	return nil
}

func (f *fakeLabelRepo) Delete(_ context.Context, _ uint64, _ string, hash string) (int64, error) {
	f.deleted = append(f.deleted, hash)
	if _, ok := f.rows[hash]; ok {
		delete(f.rows, hash)
		return 1, nil
	}
	return 0, nil
}

func tenantIdentityCtx() context.Context {
	return context.WithValue(context.Background(), types.TenantIDContextKey, uint64(42))
}

func TestResolveSessionIdentitiesPrefersLabelOverDirectory(t *testing.T) {
	hash := types.IMContactIdentityHash("wecom", "open-1")
	labels := &fakeLabelRepo{rows: map[string]*types.IMContactLabel{
		hash: {TenantID: 42, Platform: "wecom", IdentityHash: hash, DisplayName: "张三（运维）"},
	}}
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
		"s2": {ID: "s2", IMPlatform: "wecom", UserID: "open-2"},
	}}
	resolver := &fakeContactResolver{reply: map[string]wecomcontact.Identity{
		"open-2": {Name: "李四", Resolved: true},
	}}
	svc := &ChannelIdentityService{
		sessions: sessions, settings: &fakeChannelSettings{strings: map[string]string{
			"wecom.contact.corp_id": "corp", "wecom.contact.secret": "secret",
		}}, resolver: resolver, labels: labels,
	}

	got := svc.ResolveSessionIdentities(tenantIdentityCtx(), []string{"s1", "s2"})
	if got["s1"].DisplayName != "张三（运维）" || !got["s1"].Resolved || got["s1"].Source != "label" {
		t.Fatalf("s1 = %+v, want labeled identity", got["s1"])
	}
	if got["s2"].DisplayName != "李四" || got["s2"].Source != "" {
		t.Fatalf("s2 = %+v, want directory identity", got["s2"])
	}
	for _, id := range resolver.got {
		if id == "open-1" {
			t.Fatalf("labeled sender must skip the directory lookup: %v", resolver.got)
		}
	}
}

func TestResolveSessionIdentitiesLabelWorksWithoutDirectoryConfig(t *testing.T) {
	hash := types.IMContactIdentityHash("wecom", "open-1")
	labels := &fakeLabelRepo{rows: map[string]*types.IMContactLabel{
		hash: {TenantID: 42, Platform: "wecom", IdentityHash: hash, DisplayName: "张三"},
	}}
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
		"s2": {ID: "s2", IMPlatform: "wecom", UserID: "open-2"},
	}}
	svc := &ChannelIdentityService{
		sessions: sessions, settings: &fakeChannelSettings{strings: map[string]string{}},
		resolver: &fakeContactResolver{}, labels: labels,
	}

	got := svc.ResolveSessionIdentities(tenantIdentityCtx(), []string{"s1", "s2"})
	if !got["s1"].Resolved || got["s1"].DisplayName != "张三" {
		t.Fatalf("s1 = %+v, want label even when directory is unconfigured", got["s1"])
	}
	if got["s2"].Reason != IdentityReasonNotConfigured {
		t.Fatalf("s2 = %+v, want not_configured", got["s2"])
	}
}

func TestSetLabelValidatesFallsBackAndUpsertsHash(t *testing.T) {
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
		"s2": {ID: "s2", IMPlatform: "feishu", UserID: "open-2"},
	}}
	labels := &fakeLabelRepo{}
	svc := &ChannelIdentityService{sessions: sessions, labels: labels}
	ctx := tenantIdentityCtx()

	identity, err := svc.SetLabel(ctx, "s1", "  张三（运维） ", "admin-1")
	if err != nil {
		t.Fatalf("SetLabel returned error: %v", err)
	}
	if identity.DisplayName != "张三（运维）" || identity.Source != "label" || !identity.Resolved {
		t.Fatalf("identity = %+v", identity)
	}
	wantHash := types.IMContactIdentityHash("wecom", "open-1")
	if labels.upserted == nil || labels.upserted.IdentityHash != wantHash {
		t.Fatalf("upserted = %+v, want hash %s", labels.upserted, wantHash)
	}
	if labels.upserted.TenantID != 42 || labels.upserted.Platform != "wecom" ||
		labels.upserted.UpdatedBy != "admin-1" {
		t.Fatalf("stored label = %+v", labels.upserted)
	}

	for _, bad := range []string{"", "   ", "a\nb", strings.Repeat("长", maxChannelLabelRunes+1)} {
		if _, err := svc.SetLabel(ctx, "s1", bad, "admin-1"); !errors.Is(err, ErrChannelLabelInvalidName) {
			t.Fatalf("name %q: err = %v, want invalid name", bad, err)
		}
	}
	if _, err := svc.SetLabel(ctx, "missing", "张三", "admin-1"); !errors.Is(err, ErrChannelSessionNotFound) {
		t.Fatalf("missing session err = %v", err)
	}
	if _, err := svc.SetLabel(ctx, "s2", "张三", "admin-1"); !errors.Is(err, ErrChannelLabelUnsupported) {
		t.Fatalf("unsupported platform err = %v", err)
	}
}

func TestSessionExistsRequiresWeComChannelMapping(t *testing.T) {
	sessions := &fakeChannelSessions{
		sessions: map[string]*types.Session{
			"s-wecom": {ID: "s-wecom"},
			"s-web":   {ID: "s-web", UserID: "user-1"},
			"s-other": {ID: "s-other"},
		},
		senders: map[string]channelSender{
			"s-wecom": {platform: "wecom", userID: "open-1"},
			"s-other": {platform: "feishu", userID: "ou-1"},
		},
	}
	svc := &ChannelIdentityService{sessions: sessions}
	ctx := context.Background()
	cases := []struct {
		id   string
		want bool
	}{
		{"s-wecom", true},
		{"s-web", false},
		{"s-other", false},
		{"missing", false},
		{"", false},
	}
	for _, tc := range cases {
		got, err := svc.SessionExists(ctx, tc.id)
		if err != nil {
			t.Fatalf("SessionExists(%q) error: %v", tc.id, err)
		}
		if got != tc.want {
			t.Fatalf("SessionExists(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestClearLabelDeletesByHash(t *testing.T) {
	hash := types.IMContactIdentityHash("wecom", "open-1")
	sessions := &fakeChannelSessions{sessions: map[string]*types.Session{
		"s1": {ID: "s1", IMPlatform: "wecom", UserID: "open-1"},
	}}
	labels := &fakeLabelRepo{rows: map[string]*types.IMContactLabel{
		hash: {TenantID: 42, Platform: "wecom", IdentityHash: hash, DisplayName: "张三"},
	}}
	svc := &ChannelIdentityService{sessions: sessions, labels: labels}
	ctx := tenantIdentityCtx()

	removed, err := svc.ClearLabel(ctx, "s1")
	if err != nil || !removed {
		t.Fatalf("ClearLabel = %v, %v; want removed", removed, err)
	}
	if len(labels.deleted) != 1 || labels.deleted[0] != hash {
		t.Fatalf("deleted = %v, want [%s]", labels.deleted, hash)
	}
	removed, err = svc.ClearLabel(ctx, "s1")
	if err != nil || removed {
		t.Fatalf("second ClearLabel = %v, %v; want false", removed, err)
	}
}
