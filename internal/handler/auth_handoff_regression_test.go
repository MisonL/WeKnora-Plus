package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func TestOIDCHandoffSnapshotsAreIndependent(t *testing.T) {
	store := newOIDCHandoffStore()
	original := &types.OIDCCallbackResponse{Success: true, Token: "access", RefreshToken: "refresh"}
	id, err := store.put(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	original.Token = "changed-after-put"
	first, ok, err := store.peek(context.Background(), id)
	if err != nil || !ok || first.Token != "access" {
		t.Fatalf("initial snapshot: %+v, %v", first, err)
	}
	first.Token = "takeover-access"
	second, ok, err := store.peek(context.Background(), id)
	if err != nil || !ok || second.Token != "access" {
		t.Fatalf("peek mutated stored pair: %+v, %v", second, err)
	}
	taken, ok, err := store.take(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("take: %v, %v", ok, err)
	}
	taken.RefreshToken = "takeover-refresh"
	if second.RefreshToken != "refresh" {
		t.Fatal("take shares a mutable response with peek")
	}
	if _, ok, err := store.take(context.Background(), id); err != nil || ok {
		t.Fatalf("replay: %v, %v", ok, err)
	}
}

func TestOIDCHandoffConcurrentPeeksDoNotShareMutablePairs(t *testing.T) {
	store := newOIDCHandoffStore()
	id, err := store.put(context.Background(), &types.OIDCCallbackResponse{Token: "parked"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, ok, err := store.peek(context.Background(), id)
			if err != nil || !ok {
				t.Errorf("peek: %v, %v", ok, err)
				return
			}
			resp.Token = fmt.Sprintf("local-%d", i)
		}(i)
	}
	wg.Wait()
	resp, ok, err := store.take(context.Background(), id)
	if err != nil || !ok || resp.Token != "parked" {
		t.Fatalf("stored pair changed: %+v, %v", resp, err)
	}
}

type failingHandoffTake struct {
	oidcHandoffBackend
	err error
}

func (s *failingHandoffTake) take(ctx context.Context, id string) (*types.OIDCCallbackResponse, bool, error) {
	if s.err != nil {
		return nil, false, s.err
	}
	return s.oidcHandoffBackend.take(ctx, id)
}

func TestOIDCExchangeRejectedPairReportsConsumptionFailure(t *testing.T) {
	store := &failingHandoffTake{oidcHandoffBackend: newOIDCHandoffStore(), err: errors.New("Redis write unavailable")}
	id, err := store.put(context.Background(), &types.OIDCCallbackResponse{Token: "revoked"})
	if err != nil {
		t.Fatal(err)
	}
	h := &AuthHandler{oidcHandoff: store, userService: &oidcCallbackStub{validateErr: service.ErrSessionRejected}}
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/oidc/exchange", h.ExchangeOIDCHandoff)
	exchange := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange", strings.NewReader(`{"handoff":"`+id+`"}`))
		req.Header.Set("Origin", "https://app.example")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := exchange(); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("consumption failure: %d %s", w.Code, w.Body.String())
	}
	if _, ok, err := store.peek(context.Background(), id); err != nil || !ok {
		t.Fatalf("handoff lost after failed consumption: %v, %v", ok, err)
	}
	store.err = nil
	if w := exchange(); w.Code != http.StatusUnauthorized {
		t.Fatalf("definitive rejection after recovery: %d %s", w.Code, w.Body.String())
	}
	if _, ok, err := store.peek(context.Background(), id); err != nil || ok {
		t.Fatalf("rejected handoff not consumed: %v, %v", ok, err)
	}
}

func TestOIDCExchangeTakeoverRejectsDeletedUser(t *testing.T) {
	r, svc, handoff := oidcExchangeFixture(t)
	svc.getUserErr = fmt.Errorf("lookup: %w", service.ErrUserNotFound)
	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange", strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessioncookie.TakeoverHeader, sessioncookie.TakeoverValue)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("deleted user: %d %s", w.Code, w.Body.String())
	}
	if svc.generateCalls != 0 {
		t.Fatal("minted for deleted user")
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		ck := responseCookie(t, w, name)
		if ck == nil || ck.Value != "" || ck.MaxAge >= 0 {
			t.Fatalf("cookie not cleared: %+v", ck)
		}
	}
}
