package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Spec revisions, change sets, and operations models (docs/openapi.yaml)
// ---------------------------------------------------------------------------

// SpecFile represents one TOML file in a spec revision.
type SpecFile struct {
	Path          string  `json:"path"`
	Hash          string  `json:"hash"`
	Size          int64   `json:"size"`
	Kind          string  `json:"kind"`
	Name          string  `json:"name"`
	Owner         string  `json:"owner"`
	AgentKind     *string `json:"agent_kind,omitempty"`
	AgentVersions *string `json:"agent_versions,omitempty"`
	Precedence    *int64  `json:"precedence,omitempty"`
	Content       *string `json:"content,omitempty"`
}

// RevisionFiles represents GET /api/v1/spec/revisions/{rev}/files.
type RevisionFiles struct {
	Revision int64      `json:"revision"`
	Items    []SpecFile `json:"items"`
}

// SpecFilesFilter selects files in ListSpecFiles.
type SpecFilesFilter struct {
	Prefix         string
	Path           string
	Kind           string
	Owner          string
	AgentKind      string
	Name           string
	IncludeContent bool
}

// FileChange represents one file upsert or deletion in a ChangeSet.
// Content must be serialized even when nil (JSON null deletes the file).
type FileChange struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

// ChangeSetCreate is the request body for POST /api/v1/change-sets.
type ChangeSetCreate struct {
	Title        string       `json:"title,omitempty"`
	Description  string       `json:"description,omitempty"`
	ExternalRef  *string      `json:"external_ref,omitempty"`
	BaseRevision *int64       `json:"base_revision,omitempty"`
	Changes      []FileChange `json:"changes,omitempty"`
}

// ApprovalRequirement describes one approval requirement on a ChangeSet.
type ApprovalRequirement struct {
	Kind        string   `json:"kind"`
	Rule        string   `json:"rule"`
	Team        *string  `json:"team,omitempty"`
	Pattern     *string  `json:"pattern,omitempty"`
	Count       int64    `json:"count"`
	FourEyes    bool     `json:"four_eyes"`
	Reason      string   `json:"reason"`
	Files       []string `json:"files,omitempty"`
	Satisfied   bool     `json:"satisfied"`
	SatisfiedBy []string `json:"satisfied_by,omitempty"`
}

// ValidationResult is the stored validation outcome on a ChangeSet.
type ValidationResult struct {
	OK          bool         `json:"ok"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// ChangeSet represents a Strataplane change set.
type ChangeSet struct {
	ID             string                `json:"id"`
	Number         int64                 `json:"number"`
	Title          string                `json:"title"`
	Description    string                `json:"description"`
	ExternalRef    *string               `json:"external_ref,omitempty"`
	State          string                `json:"state"`
	BaseRevision   int64                 `json:"base_revision"`
	Digest         string                `json:"digest"`
	Validated      bool                  `json:"validated"`
	Approved       bool                  `json:"approved"`
	FilesChanged   int                   `json:"files_changed"`
	Validation     *ValidationResult     `json:"validation,omitempty"`
	Requirements   []ApprovalRequirement `json:"requirements,omitempty"`
	MergedRevision *int64                `json:"merged_revision,omitempty"`
	Diagnostics    []Diagnostic          `json:"diagnostics,omitempty"`
}

// ChangeSetSecret represents one stageable Secret in GET /api/v1/change-sets/{id}/secrets.
type ChangeSetSecret struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

// StageSecretRequest is the request body for PUT /api/v1/change-sets/{id}/secrets/{name}.
type StageSecretRequest struct {
	Value   string `json:"value"`
	Comment string `json:"comment,omitempty"`
}

// SubmitChangeSetRequest is the request body for POST /api/v1/change-sets/{id}/submit.
type SubmitChangeSetRequest struct {
	Digest string `json:"digest"`
}

// ReviewRequest is the request body for POST /api/v1/change-sets/{id}/reviews.
type ReviewRequest struct {
	Decision string `json:"decision"`
	Digest   string `json:"digest"`
	Comment  string `json:"comment,omitempty"`
}

// Review represents a ChangeSet review record.
type Review struct {
	ID          string   `json:"id"`
	Decision    string   `json:"decision"`
	Digest      string   `json:"digest"`
	Current     bool     `json:"current"`
	ActingTeams []string `json:"acting_teams,omitempty"`
	Comment     *string  `json:"comment,omitempty"`
	CreatedAt   string   `json:"created_at"`
}

// MergeRequest is the request body for merge and quick-merge.
type MergeRequest struct {
	Digest       string `json:"digest"`
	StartRollout bool   `json:"start_rollout"`
}

// RolloutSummary captures the rollout metadata returned by merge/quick-merge.
type RolloutSummary struct {
	ID        string `json:"id"`
	Number    int64  `json:"number"`
	AgentKind string `json:"agent_kind"`
	State     string `json:"state"`
}

// Merged represents the response body of merge and quick-merge.
type Merged struct {
	Revision int64            `json:"revision"`
	Rollouts []RolloutSummary `json:"rollouts"`
}

// Operation represents GET /api/v1/operations/{id} and 202 Accepted bodies.
type Operation struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	ObjectID   string          `json:"object_id"`
	State      string          `json:"state"`
	Progress   *float64        `json:"progress,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      json.RawMessage `json:"error,omitempty"`
	CreatedAt  string          `json:"created_at"`
	FinishedAt *string         `json:"finished_at,omitempty"`
}

// ApplySpecRequest defines an atomic set of spec file changes to apply via a
// Strataplane ChangeSet.
type ApplySpecRequest struct {
	Title         string
	Description   string
	ExternalRef   *string
	Changes       []FileChange
	StagedSecrets map[string]string
	StartRollout  bool
}

// ApplySpecResult captures the outcome of ApplySpecChanges.
type ApplySpecResult struct {
	Revision        int64
	ChangeSetID     string
	ChangeSetNumber int64
	Rollouts        []RolloutSummary
	NoOp            bool
}

// ApprovalRequiredError is returned when a ChangeSet was validated and
// submitted for review but cannot be automatically approved with the
// configured credentials (for example due to four-eyes or service-account
// restrictions). The ChangeSet remains open for human approval.
type ApprovalRequiredError struct {
	ChangeSetID     string
	ChangeSetNumber int64
	Requirements    []ApprovalRequirement
	Cause           error
}

func (e *ApprovalRequiredError) Error() string {
	var pending []string
	for _, r := range e.Requirements {
		if r.Satisfied {
			continue
		}
		label := r.Kind
		if r.Team != nil && *r.Team != "" {
			label = fmt.Sprintf("team:%s", *r.Team)
		}
		if r.FourEyes {
			label += " (four-eyes)"
		}
		pending = append(pending, label)
	}
	msg := fmt.Sprintf("change set CS-%d (%s) is submitted and awaiting approval", e.ChangeSetNumber, e.ChangeSetID)
	if len(pending) > 0 {
		msg += " [" + strings.Join(pending, ", ") + "]"
	}
	if e.Cause != nil {
		msg += ": " + e.Cause.Error()
	}
	msg += ". Configure provider approver_token ($STRATAPLANE_APPROVER_TOKEN) with an eligible human reviewer token, or approve and merge the change set in Strataplane UI/stratactl and re-run apply."
	return msg
}

func (e *ApprovalRequiredError) Unwrap() error { return e.Cause }

// ---------------------------------------------------------------------------
// Spec & ChangeSet REST endpoints
// ---------------------------------------------------------------------------

// ListSpecFiles reads files from a spec revision (use "latest" for HEAD).
func (c *Client) ListSpecFiles(ctx context.Context, rev string, f SpecFilesFilter) (*RevisionFiles, error) {
	if strings.TrimSpace(rev) == "" {
		rev = "latest"
	}
	q := url.Values{}
	if f.Prefix != "" {
		q.Set("prefix", f.Prefix)
	}
	if f.Path != "" {
		q.Set("path", f.Path)
	}
	if f.Kind != "" {
		q.Set("kind", f.Kind)
	}
	if f.Owner != "" {
		q.Set("owner", f.Owner)
	}
	if f.AgentKind != "" {
		q.Set("agent_kind", f.AgentKind)
	}
	if f.Name != "" {
		q.Set("name", f.Name)
	}
	if f.IncludeContent {
		q.Set("include_content", "true")
	}
	p := "/api/v1/spec/revisions/" + url.PathEscape(rev) + "/files"
	if encoded := q.Encode(); encoded != "" {
		p += "?" + encoded
	}
	var out RevisionFiles
	if err := c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSpecFile reads a single spec file (with canonical TOML content) from a revision.
func (c *Client) GetSpecFile(ctx context.Context, rev, filePath string) (int64, *SpecFile, error) {
	res, err := c.ListSpecFiles(ctx, rev, SpecFilesFilter{
		Path:           filePath,
		IncludeContent: true,
	})
	if err != nil {
		return 0, nil, err
	}
	if len(res.Items) == 0 {
		return res.Revision, nil, ErrNotFound
	}
	f := res.Items[0]
	return res.Revision, &f, nil
}

// CreateChangeSet creates a draft change set, optionally populated with file changes.
func (c *Client) CreateChangeSet(ctx context.Context, req ChangeSetCreate) (*ChangeSet, error) {
	var out ChangeSet
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetChangeSet fetches a change set by UUID or number.
func (c *Client) GetChangeSet(ctx context.Context, id string) (*ChangeSet, error) {
	var out ChangeSet
	if err := c.do(ctx, http.MethodGet, "/api/v1/change-sets/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListChangeSetSecrets lists Secrets newly added by an open change set that can have initial values staged.
func (c *Client) ListChangeSetSecrets(ctx context.Context, id string) ([]ChangeSetSecret, error) {
	var out struct {
		Items []ChangeSetSecret `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/change-sets/"+url.PathEscape(id)+"/secrets", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// StageSecretValue stages an initial secret value on an open change set.
func (c *Client) StageSecretValue(ctx context.Context, id, name, value, comment string) error {
	return c.do(ctx, http.MethodPut,
		"/api/v1/change-sets/"+url.PathEscape(id)+"/secrets/"+url.PathEscape(name),
		StageSecretRequest{Value: value, Comment: comment}, nil)
}

// ValidateChangeSet queues asynchronous L0–L3 validation for a change set.
func (c *Client) ValidateChangeSet(ctx context.Context, id string) (*Operation, error) {
	var out Operation
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/validate", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetOperation reads an async operation status.
func (c *Client) GetOperation(ctx context.Context, id string) (*Operation, error) {
	var out Operation
	if err := c.do(ctx, http.MethodGet, "/api/v1/operations/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WaitForOperation polls an async operation until it reaches succeeded or failed.
func (c *Client) WaitForOperation(ctx context.Context, id string) (*Operation, error) {
	wait := c.PollInterval
	if wait <= 0 {
		wait = 250 * time.Millisecond
	}
	for {
		op, err := c.GetOperation(ctx, id)
		if err != nil {
			return nil, err
		}
		switch op.State {
		case "succeeded", "failed":
			return op, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 2*time.Second)
	}
}

// SubmitChangeSet transitions a validated draft change set to in_review.
func (c *Client) SubmitChangeSet(ctx context.Context, id, digest string) (*ChangeSet, error) {
	var out ChangeSet
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/submit", SubmitChangeSetRequest{Digest: digest}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateReview records an approval/rejection/comment on a change set.
func (c *Client) CreateReview(ctx context.Context, id string, req ReviewRequest) (*Review, error) {
	var out Review
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/reviews", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MergeChangeSet merges an approved change set into a new spec revision.
func (c *Client) MergeChangeSet(ctx context.Context, id string, req MergeRequest) (*Merged, error) {
	var out Merged
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/merge", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// QuickMergeChangeSet validates and merges a change set in one call when no approval is required.
func (c *Client) QuickMergeChangeSet(ctx context.Context, id string, req MergeRequest) (*Merged, error) {
	var out Merged
	if err := c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/quick-merge", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CloseChangeSet closes an open change set without merging.
func (c *Client) CloseChangeSet(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/change-sets/"+url.PathEscape(id)+"/close", nil, nil)
}

// ApplySpecChanges executes an atomic spec update through Strataplane's native
// ChangeSet workflow: create -> stage any new secrets -> quick-merge (or
// validate -> submit -> auto-approve with approver_token/token -> merge).
// Concurrent calls on the same Client are serialized and stale-base conflicts
// from external commits are retried up to 3 times.
func (c *Client) ApplySpecChanges(ctx context.Context, req ApplySpecRequest) (*ApplySpecResult, error) {
	if c.specMu != nil {
		c.specMu.Lock()
		defer c.specMu.Unlock()
	}

	changes := make([]FileChange, len(req.Changes))
	copy(changes, req.Changes)
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })

	const maxStaleRetries = 3
	for attempt := 1; attempt <= maxStaleRetries; attempt++ {
		res, stale, err := c.applySpecOnce(ctx, req, changes)
		if err == nil {
			return res, nil
		}
		if stale && attempt < maxStaleRetries {
			continue
		}
		return nil, err
	}
	return nil, errors.New("strataplane: exceeded retries applying spec change set")
}

func (c *Client) applySpecOnce(ctx context.Context, req ApplySpecRequest, changes []FileChange) (*ApplySpecResult, bool, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "OpenTofu spec update"
	}
	cs, err := c.CreateChangeSet(ctx, ChangeSetCreate{
		Title:       title,
		Description: req.Description,
		ExternalRef: req.ExternalRef,
		Changes:     changes,
	})
	if err != nil {
		return nil, false, err
	}

	if cs.FilesChanged == 0 {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return &ApplySpecResult{
			Revision: cs.BaseRevision,
			NoOp:     true,
		}, false, nil
	}

	// Stage initial values for any newly added Secret objects whose name appears
	// in StagedSecrets. Existing Secrets are skipped so declared write-only maps
	// remain idempotent across later updates.
	if len(req.StagedSecrets) > 0 {
		stageable, err := c.ListChangeSetSecrets(ctx, cs.ID)
		if err != nil {
			_ = c.CloseChangeSet(ctx, cs.ID)
			return nil, false, fmt.Errorf("list stageable secrets for CS-%d: %w", cs.Number, err)
		}
		for _, s := range stageable {
			val, ok := req.StagedSecrets[s.Name]
			if !ok && len(stageable) == 1 {
				val, ok = req.StagedSecrets["*"]
			}
			if !ok {
				continue
			}
			if err := c.StageSecretValue(ctx, cs.ID, s.Name, val, "staged by terraform-provider-strataplane"); err != nil {
				_ = c.CloseChangeSet(ctx, cs.ID)
				return nil, false, fmt.Errorf("stage secret %q on CS-%d: %w", s.Name, cs.Number, err)
			}
		}
	}

	// Fast path: quick-merge validates and merges in one step when no review is required.
	merged, err := c.QuickMergeChangeSet(ctx, cs.ID, MergeRequest{
		Digest:       cs.Digest,
		StartRollout: req.StartRollout,
	})
	if err == nil {
		return &ApplySpecResult{
			Revision:        merged.Revision,
			ChangeSetID:     cs.ID,
			ChangeSetNumber: cs.Number,
			Rollouts:        merged.Rollouts,
		}, false, nil
	}

	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, err
	}
	if apiErr.Status == http.StatusConflict && apiErr.Code == "change_set.stale_base" {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, true, err
	}
	if apiErr.Status != http.StatusConflict || apiErr.Code != "change_set.review_required" {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, err
	}

	// Review path: validate -> submit -> approve -> merge.
	op, err := c.ValidateChangeSet(ctx, cs.ID)
	if err != nil {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, fmt.Errorf("validate CS-%d: %w", cs.Number, err)
	}
	op, err = c.WaitForOperation(ctx, op.ID)
	if err != nil {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, fmt.Errorf("wait for validation of CS-%d: %w", cs.Number, err)
	}
	if op.State == "failed" {
		_ = c.CloseChangeSet(ctx, cs.ID)
		detail := strings.TrimSpace(string(op.Error))
		if detail == "" {
			detail = "validation operation failed"
		}
		return nil, false, fmt.Errorf("validation failed for CS-%d: %s", cs.Number, detail)
	}

	cs, err = c.GetChangeSet(ctx, cs.ID)
	if err != nil {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, err
	}
	if !cs.Validated {
		_ = c.CloseChangeSet(ctx, cs.ID)
		msg := fmt.Sprintf("change set CS-%d failed spec validation", cs.Number)
		if cs.Validation != nil {
			if summary := FormatDiagnostics(cs.Validation.Diagnostics); summary != "" {
				msg += ": " + summary
			}
		}
		return nil, false, errors.New(msg)
	}

	cs, err = c.SubmitChangeSet(ctx, cs.ID, cs.Digest)
	if err != nil {
		_ = c.CloseChangeSet(ctx, cs.ID)
		return nil, false, fmt.Errorf("submit CS-%d: %w", cs.Number, err)
	}

	if !cs.Approved {
		approver := c.Approver()
		_, revErr := approver.CreateReview(ctx, cs.ID, ReviewRequest{
			Decision: "approve",
			Digest:   cs.Digest,
			Comment:  "Approved by terraform-provider-strataplane",
		})
		if revErr != nil {
			var revAPI *APIError
			if errors.As(revErr, &revAPI) && (revAPI.Status == http.StatusForbidden || revAPI.Status == http.StatusConflict) {
				// Leave the submitted ChangeSet open so a human can approve it.
				return nil, false, &ApprovalRequiredError{
					ChangeSetID:     cs.ID,
					ChangeSetNumber: cs.Number,
					Requirements:    cs.Requirements,
					Cause:           revErr,
				}
			}
			return nil, false, fmt.Errorf("approve CS-%d: %w", cs.Number, revErr)
		}
		cs, err = c.GetChangeSet(ctx, cs.ID)
		if err != nil {
			return nil, false, err
		}
		if !cs.Approved {
			return nil, false, &ApprovalRequiredError{
				ChangeSetID:     cs.ID,
				ChangeSetNumber: cs.Number,
				Requirements:    cs.Requirements,
			}
		}
	}

	merged, err = c.MergeChangeSet(ctx, cs.ID, MergeRequest{
		Digest:       cs.Digest,
		StartRollout: req.StartRollout,
	})
	if err != nil {
		var mergeErr *APIError
		if errors.As(err, &mergeErr) && mergeErr.Status == http.StatusConflict && mergeErr.Code == "change_set.stale_base" {
			_ = c.CloseChangeSet(ctx, cs.ID)
			return nil, true, err
		}
		return nil, false, fmt.Errorf("merge CS-%d: %w", cs.Number, err)
	}
	return &ApplySpecResult{
		Revision:        merged.Revision,
		ChangeSetID:     cs.ID,
		ChangeSetNumber: cs.Number,
		Rollouts:        merged.Rollouts,
	}, false, nil
}
