// Package client implements a typed HTTP client for the Strataplane Management
// REST API (/api/v1/*).
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultEndpoint is the Strataplane SaaS control-plane base URL.
const DefaultEndpoint = "https://app.strataplane.com"

// ErrNotFound is returned when the Strataplane API responds with HTTP 404.
var ErrNotFound = errors.New("strataplane: resource not found")

// Diagnostic is a structured validation diagnostic inside an RFC 9457 Problem
// or ChangeSet validation result.
type Diagnostic struct {
	Level    string  `json:"level,omitempty"`
	Severity string  `json:"severity,omitempty"`
	Code     string  `json:"code,omitempty"`
	File     string  `json:"file,omitempty"`
	Path     string  `json:"path,omitempty"`
	Line     *uint32 `json:"line,omitempty"`
	Message  string  `json:"message,omitempty"`
}

// FormatDiagnostics formats a slice of diagnostics into a concise human-readable summary.
func FormatDiagnostics(diags []Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		if d.Message == "" {
			continue
		}
		var loc string
		switch {
		case d.File != "" && d.Path != "":
			loc = d.File + " (" + d.Path + ")"
		case d.File != "":
			loc = d.File
		case d.Path != "":
			loc = d.Path
		}
		if d.Line != nil && loc != "" {
			loc = fmt.Sprintf("%s:%d", loc, *d.Line)
		}
		if loc != "" {
			parts = append(parts, loc+": "+d.Message)
		} else {
			parts = append(parts, d.Message)
		}
	}
	return strings.Join(parts, "; ")
}

// APIError captures an RFC 9457 Problem Details error returned by Strataplane.
type APIError struct {
	Status      int
	Code        string
	Title       string
	Detail      string
	RequestID   string
	Diagnostics []Diagnostic
}

func (e *APIError) Error() string {
	var msg string
	switch {
	case e.Detail != "" && e.Code != "":
		msg = fmt.Sprintf("strataplane API %d (%s): %s", e.Status, e.Code, e.Detail)
	case e.Detail != "":
		msg = fmt.Sprintf("strataplane API %d: %s", e.Status, e.Detail)
	case e.Code != "":
		msg = fmt.Sprintf("strataplane API %d (%s): %s", e.Status, e.Code, e.Title)
	default:
		msg = fmt.Sprintf("strataplane API %d: %s", e.Status, e.Title)
	}
	if e.Status == http.StatusPreconditionFailed {
		msg += " (resource changed concurrently; refresh state and re-apply)"
	}
	if len(e.Diagnostics) > 0 {
		if summary := FormatDiagnostics(e.Diagnostics); summary != "" {
			msg += " — " + summary
		}
	}
	if e.RequestID != "" {
		msg += fmt.Sprintf(" [request %s]", e.RequestID)
	}
	return msg
}

// Options configures a Strataplane REST client.
type Options struct {
	Endpoint      string
	Token         string
	ApproverToken string
	UserAgent     string
	CACertFile    string
	Timeout       time.Duration
}

// Client talks to a Strataplane control plane using a tenant-scoped API token.
type Client struct {
	endpoint      string
	token         string
	approverToken string
	userAgent     string
	http          *http.Client
	Backoff       time.Duration
	PollInterval  time.Duration
	Attempts      int
	specMu        *sync.Mutex
}

// New constructs a validated Strataplane REST client.
func New(opts Options) (*Client, error) {
	endpoint := strings.TrimSpace(opts.Endpoint)
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("endpoint must be an http(s) URL, got %q", endpoint)
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("endpoint must not include a path, got %q", endpoint)
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		return nil, errors.New("token must be non-empty")
	}
	transport, err := TransportWithCA(opts.CACertFile)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &Client{
		endpoint:      strings.TrimRight(u.String(), "/"),
		token:         token,
		approverToken: strings.TrimSpace(opts.ApproverToken),
		userAgent:     opts.UserAgent,
		http:          &http.Client{Transport: transport, Timeout: timeout},
		Backoff:       time.Second,
		PollInterval:  250 * time.Millisecond,
		Attempts:      6,
		specMu:        &sync.Mutex{},
	}, nil
}

// Approver returns a client authenticated with ApproverToken when configured,
// or the primary client otherwise.
func (c *Client) Approver() *Client {
	if c.approverToken == "" {
		return c
	}
	clone := *c
	clone.token = c.approverToken
	return &clone
}

// TransportWithCA clones http.DefaultTransport with RFC 6761 .localhost
// loopback resolution and an optional PEM CA certificate file.
func TransportWithCA(caCertFile string) (http.RoundTripper, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err == nil && strings.HasSuffix(strings.ToLower(host), ".localhost") {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return dialer.DialContext(ctx, network, addr)
	}
	if strings.TrimSpace(caCertFile) != "" {
		pemBytes, err := os.ReadFile(strings.TrimSpace(caCertFile))
		if err != nil {
			return nil, fmt.Errorf("read ca_cert_file %q: %w", caCertFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("ca_cert_file %q contains no valid PEM certificates", caCertFile)
		}
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return transport, nil
}

func newIdempotencyKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "tf-" + hex.EncodeToString(b[:])
}

type reqOpts struct {
	contentType string
	ifMatch     string
}

func (c *Client) doOpts(ctx context.Context, method, path string, reqBody, out any, opts reqOpts) (string, error) {
	var rawBody []byte
	if reqBody != nil {
		var err error
		rawBody, err = json.Marshal(reqBody)
		if err != nil {
			return "", fmt.Errorf("marshal request: %w", err)
		}
	}
	idempotencyKey := ""
	if method != http.MethodGet {
		idempotencyKey = newIdempotencyKey()
	}
	contentType := opts.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	attempts := c.Attempts
	if attempts <= 0 {
		attempts = 1
	}
	wait := c.Backoff
	if wait <= 0 {
		wait = time.Second
	}

	for attempt := 1; ; attempt++ {
		var bodyReader io.Reader
		if rawBody != nil {
			bodyReader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bodyReader)
		if err != nil {
			return "", fmt.Errorf("build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/json")
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		if opts.ifMatch != "" {
			req.Header.Set("If-Match", opts.ifMatch)
		}
		if rawBody != nil {
			req.Header.Set("Content-Type", contentType)
		}

		resp, err := c.http.Do(req)
		retry := false
		var respBytes []byte
		var etag string
		if err != nil {
			retry = ctx.Err() == nil
			err = fmt.Errorf("%s %s: %w", method, path, err)
		} else {
			etag = resp.Header.Get("ETag")
			var rerr error
			respBytes, rerr = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			_ = resp.Body.Close()
			if rerr != nil {
				err = fmt.Errorf("read response: %w", rerr)
				retry = ctx.Err() == nil
			} else if resp.StatusCode == http.StatusNotFound {
				return "", ErrNotFound
			} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				apiErr := &APIError{
					Status:    resp.StatusCode,
					RequestID: resp.Header.Get("X-Request-Id"),
				}
				var prob struct {
					Code        string       `json:"code"`
					Title       string       `json:"title"`
					Detail      string       `json:"detail"`
					RequestID   string       `json:"request_id"`
					Diagnostics []Diagnostic `json:"diagnostics"`
				}
				if json.Unmarshal(respBytes, &prob) == nil {
					apiErr.Code = prob.Code
					apiErr.Title = prob.Title
					apiErr.Detail = prob.Detail
					apiErr.Diagnostics = prob.Diagnostics
					if prob.RequestID != "" {
						apiErr.RequestID = prob.RequestID
					}
				}
				if apiErr.Detail == "" && apiErr.Title == "" {
					apiErr.Detail = strings.TrimSpace(string(respBytes))
				}
				err = apiErr
				retry = resp.StatusCode == http.StatusTooManyRequests ||
					resp.StatusCode == http.StatusServiceUnavailable ||
					(resp.StatusCode == http.StatusConflict && apiErr.Code == "idempotency.in_progress")
				if retry {
					if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && s > 0 {
						wait = min(time.Duration(s)*time.Second, 30*time.Second)
					}
				}
			}
		}

		if err == nil {
			if out != nil && len(respBytes) > 0 {
				if derr := json.Unmarshal(respBytes, out); derr != nil {
					return "", fmt.Errorf("decode response for %s %s: %w", method, path, derr)
				}
			}
			return etag, nil
		}
		if !retry || attempt >= attempts {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 8*time.Second)
	}
}

func (c *Client) do(ctx context.Context, method, path string, reqBody, out any) error {
	_, err := c.doOpts(ctx, method, path, reqBody, out, reqOpts{})
	return err
}

// ---------------------------------------------------------------------------
// Domain models matching docs/openapi.yaml
// ---------------------------------------------------------------------------

// TenantLimits describes a tenant's configured limits.
type TenantLimits struct {
	Agents                  *int64 `json:"agents,omitempty"`
	ObjectBytes             *int64 `json:"object_bytes,omitempty"`
	ChatBytes               *int64 `json:"chat_bytes,omitempty"`
	APIRate                 *int64 `json:"api_rate,omitempty"`
	AssistantBudgetMicroEUR *int64 `json:"assistant_budget_micro_eur,omitempty"`
}

// TenantUsage describes a tenant's current usage counters.
type TenantUsage struct {
	Agents                  int64 `json:"agents"`
	ObjectBytes             int64 `json:"object_bytes"`
	ChatBytes               int64 `json:"chat_bytes"`
	AssistantBudgetMicroEUR int64 `json:"assistant_budget_micro_eur"`
	AssistantTokens         int64 `json:"assistant_tokens"`
}

// Tenant represents GET /api/v1/tenant.
type Tenant struct {
	ID          string       `json:"id"`
	Slug        string       `json:"slug"`
	DisplayName string       `json:"display_name"`
	State       string       `json:"state"`
	Limits      TenantLimits `json:"limits"`
	Usage       TenantUsage  `json:"usage"`
	CreatedAt   string       `json:"created_at"`
	ExternalID  *string      `json:"external_id,omitempty"`
}

// User represents a member in GET /api/v1/users.
type User struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Issuer      string   `json:"issuer"`
	Subject     string   `json:"subject"`
	Email       *string  `json:"email,omitempty"`
	DisplayName string   `json:"display_name"`
	Teams       []string `json:"teams"`
	Disabled    bool     `json:"disabled"`
	LastLoginAt *string  `json:"last_login_at,omitempty"`
}

// Team represents a tenant team (/api/v1/teams).
type Team struct {
	ID          string  `json:"id"`
	Slug        string  `json:"slug"`
	DisplayName string  `json:"display_name"`
	Source      string  `json:"source"`
	ExternalID  *string `json:"external_id,omitempty"`
	Members     []User  `json:"members,omitempty"`
}

// TeamCreate is the request body for POST /api/v1/teams.
type TeamCreate struct {
	Slug        string  `json:"slug"`
	DisplayName string  `json:"display_name"`
	Source      *string `json:"source,omitempty"`
	ExternalID  *string `json:"external_id,omitempty"`
}

// TeamUpdate is the request body for PATCH /api/v1/teams/{id}.
type TeamUpdate struct {
	DisplayName *string `json:"display_name,omitempty"`
	ExternalID  *string `json:"external_id"`
}

// ServiceAccount represents a service account (/api/v1/service-accounts).
type ServiceAccount struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Owner       *string `json:"owner,omitempty"`
	CreatedAt   string  `json:"created_at"`
}

// ServiceAccountCreate is the request body for POST /api/v1/service-accounts.
type ServiceAccountCreate struct {
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	Owner       *string `json:"owner,omitempty"`
}

// ActorRef identifies the owner of a token or secret version.
type ActorRef struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
}

// APIToken represents metadata for an API token (/api/v1/tokens).
type APIToken struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Owner      ActorRef `json:"owner"`
	Roles      []string `json:"roles,omitempty"`
	ExpiresAt  *string  `json:"expires_at,omitempty"`
	LastUsedAt *string  `json:"last_used_at,omitempty"`
	Revoked    bool     `json:"revoked"`
}

// APITokenCreate is the request body for POST /api/v1/tokens.
type APITokenCreate struct {
	Name             string   `json:"name"`
	ServiceAccountID *string  `json:"service_account_id,omitempty"`
	Roles            []string `json:"roles,omitempty"`
	ExpiresAt        *string  `json:"expires_at,omitempty"`
}

// APITokenCreated is returned by POST /api/v1/tokens with the one-time secret.
type APITokenCreated struct {
	APIToken
	Token string `json:"token"`
}

// RoleBindingScope is the discriminated union for RoleBinding.scope.
type RoleBindingScope struct {
	Tenant   *bool           `json:"tenant,omitempty"`
	Owner    *string         `json:"owner,omitempty"`
	Selector json.RawMessage `json:"selector,omitempty"`
}

// RoleBinding represents a Cedar role binding (/api/v1/role-bindings).
type RoleBinding struct {
	ID          string           `json:"id"`
	SubjectKind string           `json:"subject_kind"`
	SubjectID   string           `json:"subject_id"`
	Role        string           `json:"role"`
	Scope       RoleBindingScope `json:"scope"`
	CreatedAt   string           `json:"created_at"`
	ExpiresAt   *string          `json:"expires_at,omitempty"`
	Expired     bool             `json:"expired"`
	ReviewDue   *string          `json:"review_due,omitempty"`
	Due         bool             `json:"due"`
	ReviewedBy  *string          `json:"reviewed_by,omitempty"`
	ReviewedAt  *string          `json:"reviewed_at,omitempty"`
}

// RoleBindingCreate is the request body for POST /api/v1/role-bindings.
type RoleBindingCreate struct {
	SubjectKind string           `json:"subject_kind"`
	SubjectID   string           `json:"subject_id"`
	Role        string           `json:"role"`
	Scope       RoleBindingScope `json:"scope"`
	ExpiresAt   *string          `json:"expires_at,omitempty"`
	ReviewDue   *string          `json:"review_due,omitempty"`
}

// EnrollmentToken represents metadata for an agent enrollment token.
type EnrollmentToken struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	AgentKind        string            `json:"agent_kind"`
	Labels           map[string]string `json:"labels"`
	HostKind         string            `json:"host_kind"`
	HostAvailability string            `json:"host_availability"`
	Owner            *string           `json:"owner,omitempty"`
	Mode             string            `json:"mode"`
	RequiresApproval bool              `json:"requires_approval"`
	MaxUses          *int32            `json:"max_uses,omitempty"`
	ExpiresAt        *string           `json:"expires_at,omitempty"`
	Prefix           string            `json:"prefix"`
	Uses             int32             `json:"uses"`
	Revoked          bool              `json:"revoked"`
	CreatedAt        string            `json:"created_at"`
}

// EnrollmentTokenCreate is the request body for POST /api/v1/enrollment-tokens.
type EnrollmentTokenCreate struct {
	Name             string            `json:"name"`
	AgentKind        string            `json:"agent_kind"`
	Labels           map[string]string `json:"labels,omitempty"`
	HostKind         *string           `json:"host_kind,omitempty"`
	HostAvailability *string           `json:"host_availability,omitempty"`
	Owner            *string           `json:"owner,omitempty"`
	Mode             *string           `json:"mode,omitempty"`
	RequiresApproval *bool             `json:"requires_approval,omitempty"`
	MaxUses          *int32            `json:"max_uses,omitempty"`
	ExpiresAt        *string           `json:"expires_at,omitempty"`
}

// EnrollmentTokenCreated is returned by POST /api/v1/enrollment-tokens.
type EnrollmentTokenCreated struct {
	EnrollmentToken
	Token    string `json:"token"`
	AgentURL string `json:"agent_url"`
}

// TrustAnchor represents a client-certificate CA trust anchor.
type TrustAnchor struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	CAPEM       string  `json:"ca_pem"`
	CRLURL      *string `json:"crl_url,omitempty"`
	HostMapping string  `json:"host_mapping"`
	Subject     string  `json:"subject,omitempty"`
	NotAfter    string  `json:"not_after,omitempty"`
}

// TrustAnchorCreate is the request body for POST /api/v1/trust-anchors.
type TrustAnchorCreate struct {
	Name        string  `json:"name"`
	CAPEM       string  `json:"ca_pem"`
	CRLURL      *string `json:"crl_url,omitempty"`
	HostMapping *string `json:"host_mapping,omitempty"`
}

// NetworkZone maps a CIDR block to automatic host labels.
type NetworkZone struct {
	ID     string            `json:"id"`
	CIDR   string            `json:"cidr"`
	Labels map[string]string `json:"labels"`
}

// NetworkZoneCreate is the request body for POST /api/v1/network-zones.
type NetworkZoneCreate struct {
	CIDR   string            `json:"cidr"`
	Labels map[string]string `json:"labels"`
}

// Connection represents a tenant external connection (/api/v1/connections).
type Connection struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Config        json.RawMessage `json:"config"`
	CredentialSet bool            `json:"credential_set"`
	LabelKeys     []string        `json:"label_keys"`
	Limits        json.RawMessage `json:"limits"`
	Enabled       bool            `json:"enabled"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

// ConnectionCreate is the request body for POST /api/v1/connections.
type ConnectionCreate struct {
	Name       string          `json:"name"`
	Kind       string          `json:"kind"`
	Config     json.RawMessage `json:"config,omitempty"`
	Credential *string         `json:"credential,omitempty"`
	LabelKeys  []string        `json:"label_keys,omitempty"`
	Limits     json.RawMessage `json:"limits,omitempty"`
}

// AuditSink represents an audit log export sink (/api/v1/audit/sinks).
type AuditSink struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Config        json.RawMessage `json:"config"`
	CredentialSet bool            `json:"credential_set"`
	CursorSeq     int64           `json:"cursor_seq"`
	Lag           int64           `json:"lag"`
	LastAttemptAt *string         `json:"last_attempt_at,omitempty"`
	LastError     *string         `json:"last_error,omitempty"`
	CreatedAt     string          `json:"created_at"`
}

// AuditSinkCreate is the request body for POST /api/v1/audit/sinks.
type AuditSinkCreate struct {
	Kind          string          `json:"kind"`
	Config        json.RawMessage `json:"config"`
	Credential    *string         `json:"credential,omitempty"`
	StartAfterSeq *int64          `json:"start_after_seq,omitempty"`
}

// LLMProvider represents one assistant LLM provider in GET /api/v1/assistant/providers.
type LLMProvider struct {
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	BaseURL   string          `json:"base_url"`
	APIKeySet bool            `json:"api_key_set"`
	Models    json.RawMessage `json:"models"`
	Enabled   bool            `json:"enabled"`
	Managed   bool            `json:"managed,omitempty"`
}

// LLMProviderWrite is one item in PUT /api/v1/assistant/providers.
type LLMProviderWrite struct {
	Name    string          `json:"name"`
	Kind    string          `json:"kind"`
	BaseURL string          `json:"base_url"`
	APIKey  *string         `json:"api_key,omitempty"`
	Models  json.RawMessage `json:"models"`
	Enabled *bool           `json:"enabled,omitempty"`
}

// SecretVersion represents one version of a tenant Secret.
type SecretVersion struct {
	Version   int32   `json:"version"`
	State     string  `json:"state"`
	Comment   *string `json:"comment,omitempty"`
	CreatedAt string  `json:"created_at"`
}

// Secret represents GET /api/v1/secrets/{name}.
type Secret struct {
	Name           string          `json:"name"`
	Owner          string          `json:"owner"`
	Description    *string         `json:"description,omitempty"`
	MinAssurance   string          `json:"min_assurance"`
	CurrentVersion *int32          `json:"current_version,omitempty"`
	Versions       []SecretVersion `json:"versions"`
}

// WriteSecretValueRequest is the request body for POST /api/v1/secrets/{name}/versions.
type WriteSecretValueRequest struct {
	Value   string  `json:"value"`
	Comment *string `json:"comment,omitempty"`
}

// Host represents a host in GET /api/v1/hosts.
type Host struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Availability string            `json:"availability"`
	Owner        *string           `json:"owner,omitempty"`
	Labels       map[string]string `json:"labels"`
	LastSeenAt   *string           `json:"last_seen_at,omitempty"`
}

// AgentInstance represents an enrolled agent in GET /api/v1/agents.
type AgentInstance struct {
	ID               string  `json:"id"`
	HostID           string  `json:"host_id"`
	HostName         string  `json:"host_name"`
	HostAvailability string  `json:"host_availability"`
	Kind             string  `json:"kind"`
	Version          *string `json:"version,omitempty"`
	Assurance        string  `json:"assurance"`
	Health           string  `json:"health"`
	Sync             string  `json:"sync"`
	PendingApproval  bool    `json:"pending_approval"`
	Quarantined      bool    `json:"quarantined"`
	EnrolledAt       string  `json:"enrolled_at"`
	LastSeenAt       *string `json:"last_seen_at,omitempty"`
}

// ---------------------------------------------------------------------------
// API Methods
// ---------------------------------------------------------------------------

// GetTenant returns the authenticated tenant's current record.
func (c *Client) GetTenant(ctx context.Context) (*Tenant, error) {
	var out Tenant
	if err := c.do(ctx, http.MethodGet, "/api/v1/tenant", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListUsers returns all tenant users matching optional query q (paginated).
func (c *Client) ListUsers(ctx context.Context, query string) ([]User, error) {
	var all []User
	cursor := ""
	for page := 0; page < 100; page++ {
		params := url.Values{}
		params.Set("limit", "200")
		if query != "" {
			params.Set("q", query)
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out struct {
			Items      []User  `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/users?"+params.Encode(), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if out.NextCursor == nil || *out.NextCursor == "" {
			break
		}
		cursor = *out.NextCursor
	}
	return all, nil
}

// ListTeams returns all teams in the tenant (paginated).
func (c *Client) ListTeams(ctx context.Context) ([]Team, error) {
	var all []Team
	cursor := ""
	for page := 0; page < 100; page++ {
		params := url.Values{}
		params.Set("limit", "200")
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out struct {
			Items      []Team  `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/teams?"+params.Encode(), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if out.NextCursor == nil || *out.NextCursor == "" {
			break
		}
		cursor = *out.NextCursor
	}
	return all, nil
}

// GetTeam returns a single team by UUID along with its ETag.
func (c *Client) GetTeam(ctx context.Context, id string) (*Team, string, error) {
	var out Team
	etag, err := c.doOpts(ctx, http.MethodGet, "/api/v1/teams/"+url.PathEscape(id), nil, &out, reqOpts{})
	if err != nil {
		return nil, "", err
	}
	return &out, etag, nil
}

// CreateTeam creates a team.
func (c *Client) CreateTeam(ctx context.Context, req TeamCreate) (*Team, error) {
	var out Team
	if err := c.do(ctx, http.MethodPost, "/api/v1/teams", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateTeam updates a team's display_name and/or external_id with optional If-Match.
func (c *Client) UpdateTeam(ctx context.Context, id string, req TeamUpdate, ifMatch string) (*Team, error) {
	var out Team
	_, err := c.doOpts(ctx, http.MethodPatch, "/api/v1/teams/"+url.PathEscape(id), req, &out, reqOpts{
		ifMatch: ifMatch,
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTeam deletes a team by UUID.
func (c *Client) DeleteTeam(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/teams/"+url.PathEscape(id), nil, nil)
}

// AddTeamMember adds a user to a local team.
func (c *Client) AddTeamMember(ctx context.Context, teamID, userID string) error {
	path := fmt.Sprintf("/api/v1/teams/%s/members/%s", url.PathEscape(teamID), url.PathEscape(userID))
	return c.do(ctx, http.MethodPut, path, nil, nil)
}

// RemoveTeamMember removes a user from a local team.
func (c *Client) RemoveTeamMember(ctx context.Context, teamID, userID string) error {
	path := fmt.Sprintf("/api/v1/teams/%s/members/%s", url.PathEscape(teamID), url.PathEscape(userID))
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// ListServiceAccounts lists all service accounts in the tenant.
func (c *Client) ListServiceAccounts(ctx context.Context) ([]ServiceAccount, error) {
	var out struct {
		Items []ServiceAccount `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/service-accounts", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateServiceAccount creates a service account.
func (c *Client) CreateServiceAccount(ctx context.Context, req ServiceAccountCreate) (*ServiceAccount, error) {
	var out ServiceAccount
	if err := c.do(ctx, http.MethodPost, "/api/v1/service-accounts", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteServiceAccount deletes a service account with its tokens and role bindings.
func (c *Client) DeleteServiceAccount(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/service-accounts/"+url.PathEscape(id), nil, nil)
}

// ListAPITokens lists all API tokens visible to the caller.
func (c *Client) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	var out struct {
		Items []APIToken `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/tokens", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateAPIToken creates a new API token and returns its one-time secret.
func (c *Client) CreateAPIToken(ctx context.Context, req APITokenCreate) (*APITokenCreated, error) {
	var out APITokenCreated
	if err := c.do(ctx, http.MethodPost, "/api/v1/tokens", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeAPIToken revokes an API token by UUID.
func (c *Client) RevokeAPIToken(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/tokens/"+url.PathEscape(id), nil, nil)
}

// ListRoleBindings lists all role bindings in the tenant.
func (c *Client) ListRoleBindings(ctx context.Context) ([]RoleBinding, error) {
	var out struct {
		Items []RoleBinding `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/role-bindings", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateRoleBinding creates a role binding.
func (c *Client) CreateRoleBinding(ctx context.Context, req RoleBindingCreate) (*RoleBinding, error) {
	var out RoleBinding
	if err := c.do(ctx, http.MethodPost, "/api/v1/role-bindings", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteRoleBinding deletes a role binding by UUID.
func (c *Client) DeleteRoleBinding(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/role-bindings/"+url.PathEscape(id), nil, nil)
}

// ListEnrollmentTokens lists all enrollment tokens in the tenant.
func (c *Client) ListEnrollmentTokens(ctx context.Context) ([]EnrollmentToken, error) {
	var out struct {
		Items []EnrollmentToken `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/enrollment-tokens", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateEnrollmentToken creates an enrollment token and returns its one-time secret.
func (c *Client) CreateEnrollmentToken(ctx context.Context, req EnrollmentTokenCreate) (*EnrollmentTokenCreated, error) {
	var out EnrollmentTokenCreated
	if err := c.do(ctx, http.MethodPost, "/api/v1/enrollment-tokens", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeEnrollmentToken revokes an enrollment token by UUID.
func (c *Client) RevokeEnrollmentToken(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/enrollment-tokens/"+url.PathEscape(id), nil, nil)
}

// ListTrustAnchors lists all client-certificate trust anchors.
func (c *Client) ListTrustAnchors(ctx context.Context) ([]TrustAnchor, error) {
	var out struct {
		Items []TrustAnchor `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/trust-anchors", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateTrustAnchor creates a client-certificate trust anchor.
func (c *Client) CreateTrustAnchor(ctx context.Context, req TrustAnchorCreate) (*TrustAnchor, error) {
	var out TrustAnchor
	if err := c.do(ctx, http.MethodPost, "/api/v1/trust-anchors", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTrustAnchor deletes a trust anchor by UUID.
func (c *Client) DeleteTrustAnchor(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/trust-anchors/"+url.PathEscape(id), nil, nil)
}

// ListNetworkZones lists all network zones in the tenant.
func (c *Client) ListNetworkZones(ctx context.Context) ([]NetworkZone, error) {
	var out struct {
		Items []NetworkZone `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/network-zones", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateNetworkZone creates a network zone.
func (c *Client) CreateNetworkZone(ctx context.Context, req NetworkZoneCreate) (*NetworkZone, error) {
	var out NetworkZone
	if err := c.do(ctx, http.MethodPost, "/api/v1/network-zones", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteNetworkZone deletes a network zone by UUID.
func (c *Client) DeleteNetworkZone(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/network-zones/"+url.PathEscape(id), nil, nil)
}

// ListConnections lists all connections in the tenant.
func (c *Client) ListConnections(ctx context.Context) ([]Connection, error) {
	var out struct {
		Items []Connection `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/connections", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// GetConnection fetches a single connection by UUID.
func (c *Client) GetConnection(ctx context.Context, id string) (*Connection, error) {
	var out Connection
	if err := c.do(ctx, http.MethodGet, "/api/v1/connections/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateConnection creates a new connection.
func (c *Client) CreateConnection(ctx context.Context, req ConnectionCreate) (*Connection, error) {
	var out Connection
	if err := c.do(ctx, http.MethodPost, "/api/v1/connections", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateConnection applies an RFC 7396 JSON Merge Patch to a connection.
func (c *Client) UpdateConnection(ctx context.Context, id string, patch map[string]any) (*Connection, error) {
	var out Connection
	_, err := c.doOpts(ctx, http.MethodPatch, "/api/v1/connections/"+url.PathEscape(id), patch, &out, reqOpts{
		contentType: "application/merge-patch+json",
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteConnection deletes a connection by UUID.
func (c *Client) DeleteConnection(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/connections/"+url.PathEscape(id), nil, nil)
}

// ListAuditSinks lists all audit sinks in the tenant.
func (c *Client) ListAuditSinks(ctx context.Context) ([]AuditSink, error) {
	var out struct {
		Items []AuditSink `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/audit/sinks", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// CreateAuditSink creates an audit sink.
func (c *Client) CreateAuditSink(ctx context.Context, req AuditSinkCreate) (*AuditSink, error) {
	var out AuditSink
	if err := c.do(ctx, http.MethodPost, "/api/v1/audit/sinks", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateAuditSink applies an RFC 7396 JSON Merge Patch to an audit sink.
func (c *Client) UpdateAuditSink(ctx context.Context, id string, patch map[string]any, ifMatch string) (*AuditSink, error) {
	var out AuditSink
	_, err := c.doOpts(ctx, http.MethodPatch, "/api/v1/audit/sinks/"+url.PathEscape(id), patch, &out, reqOpts{
		contentType: "application/merge-patch+json",
		ifMatch:     ifMatch,
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAuditSink deletes an audit sink by UUID.
func (c *Client) DeleteAuditSink(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/audit/sinks/"+url.PathEscape(id), nil, nil)
}

// ListAssistantProviders returns the tenant's assistant LLM providers and ETag.
func (c *Client) ListAssistantProviders(ctx context.Context) ([]LLMProvider, string, error) {
	var out struct {
		Items []LLMProvider `json:"items"`
	}
	etag, err := c.doOpts(ctx, http.MethodGet, "/api/v1/assistant/providers", nil, &out, reqOpts{})
	if err != nil {
		return nil, "", err
	}
	return out.Items, etag, nil
}

// ReplaceAssistantProviders replaces the tenant's assistant LLM provider list.
func (c *Client) ReplaceAssistantProviders(ctx context.Context, items []LLMProviderWrite, ifMatch string) ([]LLMProvider, string, error) {
	if items == nil {
		items = []LLMProviderWrite{}
	}
	var out struct {
		Items []LLMProvider `json:"items"`
	}
	etag, err := c.doOpts(ctx, http.MethodPut, "/api/v1/assistant/providers", map[string]any{"items": items}, &out, reqOpts{
		ifMatch: ifMatch,
	})
	if err != nil {
		return nil, "", err
	}
	return out.Items, etag, nil
}

// GetSecret fetches metadata and versions of a Secret by name.
func (c *Client) GetSecret(ctx context.Context, name string) (*Secret, error) {
	var out Secret
	if err := c.do(ctx, http.MethodGet, "/api/v1/secrets/"+url.PathEscape(name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WriteSecretValue creates a new encrypted version of an existing Secret.
func (c *Client) WriteSecretValue(ctx context.Context, name string, req WriteSecretValueRequest) (*SecretVersion, error) {
	var out SecretVersion
	path := fmt.Sprintf("/api/v1/secrets/%s/versions", url.PathEscape(name))
	if err := c.do(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DisableSecretVersion disables a specific version of a Secret.
func (c *Client) DisableSecretVersion(ctx context.Context, name string, version int32) error {
	path := fmt.Sprintf("/api/v1/secrets/%s/versions/%d/disable", url.PathEscape(name), version)
	return c.do(ctx, http.MethodPost, path, nil, nil)
}

// HostFilter filters GET /api/v1/hosts.
type HostFilter struct {
	Selector     string
	Kind         string
	Owner        string
	Availability string
}

// ListHosts returns all matching hosts in the tenant (paginated).
func (c *Client) ListHosts(ctx context.Context, filter HostFilter) ([]Host, error) {
	var all []Host
	cursor := ""
	for page := 0; page < 100; page++ {
		params := url.Values{}
		params.Set("limit", "200")
		if filter.Selector != "" {
			params.Set("selector", filter.Selector)
		}
		if filter.Kind != "" {
			params.Set("kind", filter.Kind)
		}
		if filter.Owner != "" {
			params.Set("owner", filter.Owner)
		}
		if filter.Availability != "" {
			params.Set("availability", filter.Availability)
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out struct {
			Items      []Host  `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/hosts?"+params.Encode(), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if out.NextCursor == nil || *out.NextCursor == "" {
			break
		}
		cursor = *out.NextCursor
	}
	return all, nil
}

// AgentFilter filters GET /api/v1/agents.
type AgentFilter struct {
	Selector string
	Kind     string
	Health   string
	Sync     string
}

// ListAgents returns all matching agent instances in the tenant (paginated).
func (c *Client) ListAgents(ctx context.Context, filter AgentFilter) ([]AgentInstance, error) {
	var all []AgentInstance
	cursor := ""
	for page := 0; page < 100; page++ {
		params := url.Values{}
		params.Set("limit", "200")
		if filter.Selector != "" {
			params.Set("selector", filter.Selector)
		}
		if filter.Kind != "" {
			params.Set("kind", filter.Kind)
		}
		if filter.Health != "" {
			params.Set("health", filter.Health)
		}
		if filter.Sync != "" {
			params.Set("sync", filter.Sync)
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		var out struct {
			Items      []AgentInstance `json:"items"`
			NextCursor *string         `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/agents?"+params.Encode(), nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if out.NextCursor == nil || *out.NextCursor == "" {
			break
		}
		cursor = *out.NextCursor
	}
	return all, nil
}
