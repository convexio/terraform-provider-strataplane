package client

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientValidation(t *testing.T) {
	if _, err := New(Options{Endpoint: "ftp://bad", Token: "spk_x"}); err == nil {
		t.Fatal("expected error for non-http scheme")
	}
	if _, err := New(Options{Endpoint: "https://app.strataplane.com/extra", Token: "spk_x"}); err == nil {
		t.Fatal("expected error for endpoint with path")
	}
	if _, err := New(Options{Endpoint: "https://app.strataplane.com", Token: ""}); err == nil {
		t.Fatal("expected error for empty token")
	}
	c, err := New(Options{Token: "spk_default"})
	if err != nil {
		t.Fatalf("unexpected error with default endpoint: %v", err)
	}
	if c.endpoint != DefaultEndpoint {
		t.Fatalf("expected default endpoint %q, got %q", DefaultEndpoint, c.endpoint)
	}
}

func TestRFC9457ErrorAndZeroSecretLeakage(t *testing.T) {
	const secretToken = "spk_super_secret_do_not_leak"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("X-Request-Id", "req-hdr-1")
		w.WriteHeader(http.StatusPreconditionFailed)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":       "about:blank",
			"title":      "Precondition Failed",
			"status":     412,
			"code":       "etag.mismatch",
			"detail":     "resource modified",
			"request_id": "req-body-42",
			"diagnostics": []map[string]string{
				{"code": "d1", "path": "display_name", "message": "stale version"},
			},
		})
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: secretToken, UserAgent: "test/1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.GetTenant(context.Background())
	if err == nil {
		t.Fatal("expected APIError")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	msg := apiErr.Error()
	for _, want := range []string{"412", "etag.mismatch", "resource modified", "refresh state", "display_name: stale version", "[request req-body-42]"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, secretToken) {
		t.Fatalf("error leaked token: %q", msg)
	}
}

func TestRetriesReuseIdempotencyKey(t *testing.T) {
	var calls atomic.Int32
	var seenKeys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if !strings.HasPrefix(key, "tf-") {
			t.Errorf("expected tf- prefixed Idempotency-Key, got %q", key)
		}
		seenKeys = append(seenKeys, key)
		n := calls.Add(1)
		switch n {
		case 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":409,"code":"idempotency.in_progress","detail":"busy"}`))
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Team{ID: "00000000-0000-0000-0000-000000000001", Slug: "ops", DisplayName: "Ops", Source: "local"})
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_test"})
	if err != nil {
		t.Fatal(err)
	}
	c.Backoff = time.Millisecond
	c.Attempts = 5

	team, err := c.CreateTeam(context.Background(), TeamCreate{Slug: "ops", DisplayName: "Ops"})
	if err != nil {
		t.Fatalf("CreateTeam failed after retries: %v", err)
	}
	if team.Slug != "ops" {
		t.Fatalf("unexpected team: %+v", team)
	}
	if len(seenKeys) != 4 {
		t.Fatalf("expected 4 attempts, got %d", len(seenKeys))
	}
	for i := 1; i < len(seenKeys); i++ {
		if seenKeys[i] != seenKeys[0] {
			t.Fatalf("idempotency key changed across retries: %v", seenKeys)
		}
	}
}

func TestMergePatchContentTypeAndETagIfMatch(t *testing.T) {
	var gotMergeCT, gotIfMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/teams/t1":
			w.Header().Set("ETag", `"v1"`)
			_ = json.NewEncoder(w).Encode(Team{ID: "t1", Slug: "ops", DisplayName: "Ops", Source: "local"})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/teams/t1":
			gotIfMatch = r.Header.Get("If-Match")
			_ = json.NewEncoder(w).Encode(Team{ID: "t1", Slug: "ops", DisplayName: "Ops 2", Source: "local"})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/connections/c1":
			gotMergeCT = r.Header.Get("Content-Type")
			_ = json.NewEncoder(w).Encode(Connection{ID: "c1", Name: "git-export", Kind: "git", Config: json.RawMessage(`{}`), Limits: json.RawMessage(`{}`), Enabled: true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_test"})
	if err != nil {
		t.Fatal(err)
	}
	_, etag, err := c.GetTeam(context.Background(), "t1")
	if err != nil || etag != `"v1"` {
		t.Fatalf("GetTeam: etag=%q err=%v", etag, err)
	}
	dn := "Ops 2"
	if _, err := c.UpdateTeam(context.Background(), "t1", TeamUpdate{DisplayName: &dn}, etag); err != nil {
		t.Fatalf("UpdateTeam: %v", err)
	}
	if gotIfMatch != `"v1"` {
		t.Fatalf("expected If-Match %q, got %q", `"v1"`, gotIfMatch)
	}
	if _, err := c.UpdateConnection(context.Background(), "c1", map[string]any{"enabled": false}); err != nil {
		t.Fatalf("UpdateConnection: %v", err)
	}
	if gotMergeCT != "application/merge-patch+json" {
		t.Fatalf("expected application/merge-patch+json, got %q", gotMergeCT)
	}
	if _, err := c.GetConnection(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		switch cursor {
		case "":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":       []User{{ID: "u1", DisplayName: "One"}},
				"next_cursor": "page2",
			})
		case "page2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":       []User{{ID: "u2", DisplayName: "Two"}},
				"next_cursor": nil,
			})
		default:
			t.Fatalf("unexpected cursor %q", cursor)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_test"})
	if err != nil {
		t.Fatal(err)
	}
	users, err := c.ListUsers(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].ID != "u1" || users[1].ID != "u2" {
		t.Fatalf("unexpected users: %+v", users)
	}
}

func TestCustomCACertFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Tenant{ID: "t1", Slug: "household", DisplayName: "Household", State: "active"})
	}))
	defer srv.Close()

	caPath := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_test", CACertFile: caPath})
	if err != nil {
		t.Fatalf("New with CA failed: %v", err)
	}
	tenant, err := c.GetTenant(context.Background())
	if err != nil {
		t.Fatalf("GetTenant over TLS with custom CA failed: %v", err)
	}
	if tenant.Slug != "household" {
		t.Fatalf("unexpected tenant: %+v", tenant)
	}

	badPath := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(badPath, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Endpoint: srv.URL, Token: "spk_test", CACertFile: badPath}); err == nil {
		t.Fatal("expected error for invalid PEM")
	}
}
