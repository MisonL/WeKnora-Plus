package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The upload must carry X-Operation-ID when the context supplies one, and omit
// it otherwise, so the server can recognize retries without affecting clients
// that do not use idempotency.
func TestCreateKnowledgeFromFileSendsOperationID(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "doc.md")
	if err := os.WriteFile(tmp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		ctx      context.Context
		wantHdr  string
		wantNone bool
	}{
		{"with operation id", WithOperationID(context.Background(), "op-abc123"), "op-abc123", false},
		{"without operation id", context.Background(), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("X-Operation-ID")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":true,"data":{"id":"doc1"}}`))
			}))
			defer srv.Close()

			c := NewClient(srv.URL)
			if _, err := c.CreateKnowledgeFromFile(tc.ctx, "kb", tmp, nil, nil, "", "", nil); err != nil {
				t.Fatalf("upload: %v", err)
			}
			if tc.wantNone && got != "" {
				t.Fatalf("X-Operation-ID = %q, want none", got)
			}
			if !tc.wantNone && got != tc.wantHdr {
				t.Fatalf("X-Operation-ID = %q, want %q", got, tc.wantHdr)
			}
		})
	}
}
