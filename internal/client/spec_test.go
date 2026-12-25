package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func strPtr(s string) *string { return &s }

func TestApplySpecChanges_QuickMergeAndStagedSecrets(t *testing.T) {
	var staged []string
	var startRolloutSeen bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets":
			var body ChangeSetCreate
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode create: %v", err)
			}
			if len(body.Changes) != 2 {
				t.Fatalf("expected 2 changes, got %d", len(body.Changes))
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID:           "cs-1",
				Number:       10,
				State:        "draft",
				BaseRevision: 3,
				Digest:       "dig-1",
				FilesChanged: 2,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/change-sets/cs-1/secrets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []ChangeSetSecret{
					{Name: "vm_token", Owner: "admins"},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/change-sets/cs-1/secrets/vm_token":
			var body StageSecretRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode stage: %v", err)
			}
			staged = append(staged, body.Value)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "vm_token", "owner": "admins"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-1/quick-merge":
			var body MergeRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode merge: %v", err)
			}
			startRolloutSeen = body.StartRollout
			_ = json.NewEncoder(w).Encode(Merged{
				Revision: 4,
				Rollouts: []RolloutSummary{{ID: "ro-1", Number: 1, AgentKind: "telegraf", State: "running"}},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_primary"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.ApplySpecChanges(context.Background(), ApplySpecRequest{
		Title: "Add route and secret",
		Changes: []FileChange{
			{Path: "routes/vm.toml", Content: strPtr("kind = \"Route\"\n")},
			{Path: "secrets/vm.toml", Content: strPtr("kind = \"Secret\"\n")},
		},
		StagedSecrets: map[string]string{
			"vm_token": "super-secret-value",
			"already":  "skipped-because-not-stageable",
		},
		StartRollout: true,
	})
	if err != nil {
		t.Fatalf("ApplySpecChanges: %v", err)
	}
	if res.NoOp || res.Revision != 4 || res.ChangeSetNumber != 10 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !startRolloutSeen {
		t.Fatal("expected start_rollout=true")
	}
	if len(staged) != 1 || staged[0] != "super-secret-value" {
		t.Fatalf("unexpected staged secrets: %v", staged)
	}
}

func TestApplySpecChanges_NoOpClosesDraft(t *testing.T) {
	closed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID:           "cs-noop",
				Number:       11,
				State:        "draft",
				BaseRevision: 7,
				Digest:       "dig-empty",
				FilesChanged: 0,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-noop/close":
			closed = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_primary"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.ApplySpecChanges(context.Background(), ApplySpecRequest{
		Changes: []FileChange{{Path: "layers/a.toml", Content: strPtr("same\n")}},
	})
	if err != nil {
		t.Fatalf("ApplySpecChanges: %v", err)
	}
	if !res.NoOp || res.Revision != 7 || !closed {
		t.Fatalf("expected noop rev 7 and closed=true, got %+v closed=%v", res, closed)
	}
}

func TestApplySpecChanges_ReviewFlowWithApproverToken(t *testing.T) {
	var opPolls int
	var reviewerAuth string
	var state = "draft"
	var validated, approved bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID:           "cs-rev",
				Number:       22,
				State:        state,
				BaseRevision: 5,
				Digest:       "dig-rev",
				FilesChanged: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-rev/quick-merge":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":   "change_set.review_required",
				"title":  "Review required",
				"detail": "settings/ requires admin approval",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-rev/validate":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(Operation{ID: "op-1", State: "queued"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/operations/op-1":
			opPolls++
			if opPolls == 1 {
				_ = json.NewEncoder(w).Encode(Operation{ID: "op-1", State: "running"})
				return
			}
			validated = true
			_ = json.NewEncoder(w).Encode(Operation{ID: "op-1", State: "succeeded"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/change-sets/cs-rev":
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID:           "cs-rev",
				Number:       22,
				State:        state,
				BaseRevision: 5,
				Digest:       "dig-rev",
				Validated:    validated,
				Approved:     approved,
				FilesChanged: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-rev/submit":
			state = "in_review"
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID:           "cs-rev",
				Number:       22,
				State:        state,
				BaseRevision: 5,
				Digest:       "dig-rev",
				Validated:    true,
				Approved:     false,
				FilesChanged: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-rev/reviews":
			reviewerAuth = r.Header.Get("Authorization")
			approved = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Review{ID: "rev-1", Decision: "approve", Digest: "dig-rev", Current: true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-rev/merge":
			if !approved {
				t.Fatal("merge called before approval")
			}
			_ = json.NewEncoder(w).Encode(Merged{Revision: 6})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, err := New(Options{
		Endpoint:      srv.URL,
		Token:         "spk_author",
		ApproverToken: "spk_second_human_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.PollInterval = time.Millisecond

	res, err := c.ApplySpecChanges(context.Background(), ApplySpecRequest{
		Changes: []FileChange{{Path: "settings/telegraf.toml", Content: strPtr("kind = \"Settings\"\n")}},
	})
	if err != nil {
		t.Fatalf("ApplySpecChanges review flow: %v", err)
	}
	if res.Revision != 6 || res.ChangeSetNumber != 22 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if reviewerAuth != "Bearer spk_second_human_admin" {
		t.Fatalf("expected approver_token auth header, got %q", reviewerAuth)
	}
}

func TestApplySpecChanges_FourEyesLeavesChangeSetOpen(t *testing.T) {
	closed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ChangeSet{ID: "cs-4e", Number: 33, State: "draft", BaseRevision: 1, Digest: "d", FilesChanged: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-4e/quick-merge":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "change_set.review_required", "detail": "four eyes"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-4e/validate":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(Operation{ID: "op-4e", State: "succeeded"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/operations/op-4e":
			_ = json.NewEncoder(w).Encode(Operation{ID: "op-4e", State: "succeeded"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/change-sets/cs-4e":
			_ = json.NewEncoder(w).Encode(ChangeSet{ID: "cs-4e", Number: 33, State: "draft", BaseRevision: 1, Digest: "d", Validated: true, FilesChanged: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-4e/submit":
			_ = json.NewEncoder(w).Encode(ChangeSet{
				ID: "cs-4e", Number: 33, State: "in_review", BaseRevision: 1, Digest: "d", Validated: true, Approved: false, FilesChanged: 1,
				Requirements: []ApprovalRequirement{{Kind: "admin", FourEyes: true, Satisfied: false}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-4e/reviews":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "authz.denied", "detail": "four eyes: the author cannot approve"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-4e/close":
			closed = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_author"})
	if err != nil {
		t.Fatal(err)
	}
	c.PollInterval = time.Millisecond

	_, err = c.ApplySpecChanges(context.Background(), ApplySpecRequest{
		Changes: []FileChange{{Path: "policies/prod.toml", Content: strPtr("kind = \"ApprovalPolicy\"\n")}},
	})
	var appErr *ApprovalRequiredError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected ApprovalRequiredError, got %v", err)
	}
	if appErr.ChangeSetNumber != 33 || closed {
		t.Fatalf("expected CS-33 kept open, got %+v closed=%v", appErr, closed)
	}
	if !strings.Contains(appErr.Error(), "STRATAPLANE_APPROVER_TOKEN") {
		t.Fatalf("expected approver_token guidance in error: %v", appErr)
	}
}

func TestApplySpecChanges_StaleBaseRetryAndValidationClose(t *testing.T) {
	var attempts atomic.Int32
	var closedIDs []string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets":
			n := attempts.Add(1)
			id := "cs-stale-1"
			if n == 2 {
				id = "cs-stale-2"
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ChangeSet{ID: id, Number: int64(n), State: "draft", BaseRevision: int64(n), Digest: "d", FilesChanged: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-stale-1/quick-merge":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "change_set.stale_base", "detail": "base behind head"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/change-sets/cs-stale-2/quick-merge":
			_ = json.NewEncoder(w).Encode(Merged{Revision: 3})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/close"):
			mu.Lock()
			closedIDs = append(closedIDs, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, err := New(Options{Endpoint: srv.URL, Token: "spk_author"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.ApplySpecChanges(context.Background(), ApplySpecRequest{
		Changes: []FileChange{{Path: "layers/a.toml", Content: strPtr("kind = \"Layer\"\n")}},
	})
	if err != nil {
		t.Fatalf("expected stale-base retry to succeed, got %v", err)
	}
	if res.Revision != 3 || attempts.Load() != 2 || len(closedIDs) != 1 {
		t.Fatalf("unexpected retry state: res=%+v attempts=%d closed=%v", res, attempts.Load(), closedIDs)
	}
}
