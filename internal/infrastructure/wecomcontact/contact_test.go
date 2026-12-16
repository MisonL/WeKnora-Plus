package wecomcontact

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeAPI struct {
	tokenCalls atomic.Int32
	batchCalls atomic.Int32
	userCalls  atomic.Int32
	token      string
	// batch maps open_userid to userid; anything else is reported invalid.
	batch map[string]string
	// users maps userid to a name/alias pair; errcode is returned when set.
	users map[string]userResponse
}

func (f *fakeAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(tokenPath, func(w http.ResponseWriter, _ *http.Request) {
		f.tokenCalls.Add(1)
		_ = json.NewEncoder(w).Encode(tokenResponse{
			AccessToken: f.token, ExpiresIn: 7200,
		})
	})
	mux.HandleFunc(openUserIDToUserIDPath, func(w http.ResponseWriter, r *http.Request) {
		f.batchCalls.Add(1)
		var req struct {
			OpenUserIDList []string `json:"open_userid_list"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := batchResponse{}
		for _, id := range req.OpenUserIDList {
			if userID, ok := f.batch[id]; ok {
				resp.UserIDList = append(resp.UserIDList, struct {
					OpenUserID string `json:"open_userid"`
					UserID     string `json:"userid"`
				}{OpenUserID: id, UserID: userID})
				continue
			}
			resp.InvalidOpenUserIDList = append(resp.InvalidOpenUserIDList, id)
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc(userGetPath, func(w http.ResponseWriter, r *http.Request) {
		f.userCalls.Add(1)
		userID := r.URL.Query().Get("userid")
		resp, ok := f.users[userID]
		if !ok {
			resp = userResponse{ErrCode: 60111, ErrMsg: "user not found"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	return mux
}

func newTestResolver(t *testing.T, api *fakeAPI) *Resolver {
	t.Helper()
	server := httptest.NewServer(api.handler())
	t.Cleanup(server.Close)
	resolver := NewResolver()
	resolver.BaseURL = server.URL
	return resolver
}

func TestResolveReturnsNamesAndAliases(t *testing.T) {
	api := &fakeAPI{
		token: "tok-1",
		batch: map[string]string{"open-a": "user-a", "open-b": "user-b"},
		users: map[string]userResponse{
			"user-a": {Name: "张三"},
			"user-b": {Name: "李四", Alias: "四哥"},
		},
	}
	resolver := newTestResolver(t, api)
	cfg := Config{CorpID: "corp", Secret: "secret"}

	got, err := resolver.Resolve(context.Background(), cfg, []string{"open-a", "open-b"})
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("resolved %d identities, want 2", len(got))
	}
	if !got["open-a"].Resolved || got["open-a"].DisplayName() != "张三" {
		t.Fatalf("open-a = %#v", got["open-a"])
	}
	if got["open-b"].DisplayName() != "李四（四哥）" {
		t.Fatalf("open-b display = %q", got["open-b"].DisplayName())
	}
	if api.tokenCalls.Load() != 1 {
		t.Fatalf("gettoken calls = %d, want 1", api.tokenCalls.Load())
	}
}

func TestResolveMarksInvisibleAndInvalidIDs(t *testing.T) {
	api := &fakeAPI{
		token: "tok-1",
		batch: map[string]string{"open-visible": "user-v"},
		users: map[string]userResponse{
			"user-v": {ErrCode: 60011, ErrMsg: "no privilege to access/modify contact/party/agent"},
		},
	}
	resolver := newTestResolver(t, api)
	cfg := Config{CorpID: "corp", Secret: "secret"}

	got, err := resolver.Resolve(context.Background(), cfg, []string{"open-visible", "open-outside"})
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	if got["open-visible"].Resolved || got["open-visible"].Reason != ReasonNotVisibleScope {
		t.Fatalf("visible identity = %#v", got["open-visible"])
	}
	if got["open-outside"].Resolved || got["open-outside"].Reason != ReasonInvalidOpenUserID {
		t.Fatalf("invalid identity = %#v", got["open-outside"])
	}
}

func TestResolveCachesResultsAndToken(t *testing.T) {
	api := &fakeAPI{
		token: "tok-1",
		batch: map[string]string{"open-a": "user-a"},
		users: map[string]userResponse{"user-a": {Name: "张三"}},
	}
	resolver := newTestResolver(t, api)
	cfg := Config{CorpID: "corp", Secret: "secret"}

	for i := 0; i < 3; i++ {
		got, err := resolver.Resolve(context.Background(), cfg, []string{"open-a"})
		if err != nil {
			t.Fatalf("Resolve #%d error: %v", i, err)
		}
		if !got["open-a"].Resolved {
			t.Fatalf("Resolve #%d did not resolve open-a", i)
		}
	}
	if api.tokenCalls.Load() != 1 {
		t.Fatalf("gettoken calls = %d, want 1", api.tokenCalls.Load())
	}
	if api.batchCalls.Load() != 1 || api.userCalls.Load() != 1 {
		t.Fatalf("batch/user calls = %d/%d, want 1/1", api.batchCalls.Load(), api.userCalls.Load())
	}
}

func TestResolveChunksLargeBatches(t *testing.T) {
	api := &fakeAPI{token: "tok-1", batch: map[string]string{}}
	resolver := newTestResolver(t, api)
	cfg := Config{CorpID: "corp", Secret: "secret", Timeout: 30 * time.Second}

	ids := make([]string, maxBatchSize+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("open-%d", i)
	}

	if _, err := resolver.Resolve(context.Background(), cfg, ids); err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	if api.batchCalls.Load() != 2 {
		t.Fatalf("batch calls = %d, want 2", api.batchCalls.Load())
	}
}

func TestResolveRedactsCredentialsFromUpstreamErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, tokenPath) {
			_ = json.NewEncoder(w).Encode(tokenResponse{
				ErrCode: 40013,
				ErrMsg:  "invalid corpid corp / secret secret",
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	resolver := NewResolver()
	resolver.BaseURL = server.URL
	cfg := Config{CorpID: "corp", Secret: "secret"}

	_, err := resolver.Resolve(context.Background(), cfg, []string{"open-a"})
	if err == nil {
		t.Fatal("expected error for invalid credentials")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaked the secret: %v", err)
	}
	if !strings.Contains(err.Error(), "40013") {
		t.Fatalf("error lost the upstream errcode: %v", err)
	}
}

func TestResolveValidatesConfig(t *testing.T) {
	resolver := NewResolver()
	if _, err := resolver.Resolve(context.Background(), Config{}, []string{"open-a"}); err == nil {
		t.Fatal("expected validation error for empty config")
	}
}
