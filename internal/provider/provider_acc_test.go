package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

const (
	testAPIToken  = "spk_test_household_admin_token"
	testTenantID  = "01a28f00-0000-7000-8000-000000000001"
	testUserID    = "01a28f00-0000-7000-8000-000000000010"
	testCreatedAt = "2026-12-25T12:00:00Z"
)

type fakeStrataplane struct {
	mu                 sync.Mutex
	seq                int
	tenant             client.Tenant
	users              map[string]client.User
	teams              map[string]*client.Team
	teamETags          map[string]string
	serviceAccounts    map[string]*client.ServiceAccount
	apiTokens          map[string]*client.APIToken
	roleBindings       map[string]*client.RoleBinding
	enrollmentTokens   map[string]*client.EnrollmentToken
	trustAnchors       map[string]*client.TrustAnchor
	networkZones       map[string]*client.NetworkZone
	connections        map[string]*client.Connection
	connectionSecrets  map[string]string
	auditSinks         map[string]*client.AuditSink
	auditSinkSecrets   map[string]string
	assistantProviders []client.LLMProvider
	assistantKeys      map[string]string
	assistantETag      string
	secrets            map[string]*client.Secret
	secretValues       map[string][]string
	hosts              []client.Host
	agents             []client.AgentInstance
}

func newFakeStrataplane(t *testing.T) (*httptest.Server, *fakeStrataplane) {
	t.Helper()
	agentsLimit := int64(50)
	objLimit := int64(1073741824)
	extID := "11111111-2222-4333-8444-555555555555"
	email := "admin@example.com"
	ownerAdmins := "admins"
	ver := "1.34.0"
	lastSeen := testCreatedAt

	f := &fakeStrataplane{
		tenant: client.Tenant{
			ID:          testTenantID,
			Slug:        "household",
			DisplayName: "Household",
			State:       "active",
			ExternalID:  &extID,
			CreatedAt:   testCreatedAt,
			Limits: client.TenantLimits{
				Agents:      &agentsLimit,
				ObjectBytes: &objLimit,
			},
			Usage: client.TenantUsage{
				Agents:      2,
				ObjectBytes: 4096,
			},
		},
		users: map[string]client.User{
			testUserID: {
				ID:          testUserID,
				Kind:        "human",
				Issuer:      "https://auth.example.com",
				Subject:     "sub-1",
				Email:       &email,
				DisplayName: "Household Admin",
				Teams:       []string{"admins"},
				Disabled:    false,
			},
		},
		teams:             map[string]*client.Team{},
		teamETags:         map[string]string{},
		serviceAccounts:   map[string]*client.ServiceAccount{},
		apiTokens:         map[string]*client.APIToken{},
		roleBindings:      map[string]*client.RoleBinding{},
		enrollmentTokens:  map[string]*client.EnrollmentToken{},
		trustAnchors:      map[string]*client.TrustAnchor{},
		networkZones:      map[string]*client.NetworkZone{},
		connections:       map[string]*client.Connection{},
		connectionSecrets: map[string]string{},
		auditSinks:        map[string]*client.AuditSink{},
		auditSinkSecrets:  map[string]string{},
		assistantProviders: []client.LLMProvider{
			{
				Name:      "platform-default",
				Kind:      "openai-compatible",
				BaseURL:   "https://inference.example.com/v1",
				APIKeySet: true,
				Models:    json.RawMessage(`[{"id":"qwen-3"}]`),
				Enabled:   true,
				Managed:   true,
			},
		},
		assistantKeys: map[string]string{},
		assistantETag: `"ap-1"`,
		secrets: map[string]*client.Secret{
			"vm_ingest_password": {
				Name:         "vm_ingest_password",
				Owner:        "admins",
				MinAssurance: "token",
				Versions:     []client.SecretVersion{},
			},
		},
		secretValues: map[string][]string{},
		hosts: []client.Host{
			{
				ID:           "01a28f00-0000-7000-8000-000000000101",
				Name:         "halo",
				Kind:         "server",
				Availability: "always_on",
				Owner:        &ownerAdmins,
				Labels:       map[string]string{"os": "linux", "device_role": "workstation"},
				LastSeenAt:   &lastSeen,
			},
		},
		agents: []client.AgentInstance{
			{
				ID:               "01a28f00-0000-7000-8000-000000000201",
				HostID:           "01a28f00-0000-7000-8000-000000000101",
				HostName:         "halo",
				HostAvailability: "always_on",
				Kind:             "telegraf",
				Version:          &ver,
				Assurance:        "token",
				Health:           "ok",
				Sync:             "in_sync",
				EnrolledAt:       testCreatedAt,
				LastSeenAt:       &lastSeen,
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *fakeStrataplane) nextID(prefix string) string {
	f.seq++
	return fmt.Sprintf("01a28f99-0000-7000-8000-%s%08d", prefix, f.seq)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "about:blank",
		"title":  http.StatusText(status),
		"status": status,
		"code":   code,
		"detail": detail,
	})
}

func (f *fakeStrataplane) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testAPIToken {
		writeProblem(w, http.StatusUnauthorized, "auth.unauthorized", "invalid token")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	p := r.URL.Path
	switch {
	// Tenant
	case r.Method == http.MethodGet && p == "/api/v1/tenant":
		writeJSON(w, http.StatusOK, f.tenant)

	// Users
	case r.Method == http.MethodGet && p == "/api/v1/users":
		q := strings.ToLower(r.URL.Query().Get("q"))
		var out []client.User
		for _, u := range f.users {
			if q == "" || strings.Contains(strings.ToLower(u.DisplayName), q) {
				out = append(out, u)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out, "next_cursor": nil})

	// Teams
	case r.Method == http.MethodGet && p == "/api/v1/teams":
		var out []client.Team
		for _, t := range f.teams {
			out = append(out, *t)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out, "next_cursor": nil})
	case r.Method == http.MethodPost && p == "/api/v1/teams":
		var req client.TeamCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		src := "local"
		if req.Source != nil {
			src = *req.Source
		}
		t := &client.Team{
			ID:          f.nextID("0001"),
			Slug:        req.Slug,
			DisplayName: req.DisplayName,
			Source:      src,
			ExternalID:  req.ExternalID,
			Members:     []client.User{},
		}
		f.teams[t.ID] = t
		f.teamETags[t.ID] = fmt.Sprintf(`"team-%d"`, f.seq)
		writeJSON(w, http.StatusCreated, t)
	case strings.HasPrefix(p, "/api/v1/teams/"):
		rest := strings.TrimPrefix(p, "/api/v1/teams/")
		if strings.Contains(rest, "/members/") {
			parts := strings.SplitN(rest, "/members/", 2)
			teamID, userID := parts[0], parts[1]
			team, ok := f.teams[teamID]
			if !ok {
				writeProblem(w, http.StatusNotFound, "team.not_found", "not found")
				return
			}
			switch r.Method {
			case http.MethodPut:
				u, ok := f.users[userID]
				if !ok {
					writeProblem(w, http.StatusNotFound, "user.not_found", "not found")
					return
				}
				found := false
				for _, m := range team.Members {
					if m.ID == userID {
						found = true
						break
					}
				}
				if !found {
					team.Members = append(team.Members, u)
				}
				w.WriteHeader(http.StatusNoContent)
			case http.MethodDelete:
				kept := make([]client.User, 0, len(team.Members))
				for _, m := range team.Members {
					if m.ID != userID {
						kept = append(kept, m)
					}
				}
				team.Members = kept
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		id := rest
		team, ok := f.teams[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "team.not_found", "not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", f.teamETags[id])
			writeJSON(w, http.StatusOK, team)
		case http.MethodPatch:
			if im := r.Header.Get("If-Match"); im != "" && im != f.teamETags[id] {
				writeProblem(w, http.StatusPreconditionFailed, "etag.mismatch", "stale etag")
				return
			}
			var req client.TeamUpdate
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			if req.DisplayName != nil {
				team.DisplayName = *req.DisplayName
			}
			team.ExternalID = req.ExternalID
			f.seq++
			f.teamETags[id] = fmt.Sprintf(`"team-%d"`, f.seq)
			writeJSON(w, http.StatusOK, team)
		case http.MethodDelete:
			delete(f.teams, id)
			delete(f.teamETags, id)
			w.WriteHeader(http.StatusNoContent)
		}

	// Service accounts
	case r.Method == http.MethodGet && p == "/api/v1/service-accounts":
		var out []client.ServiceAccount
		for _, sa := range f.serviceAccounts {
			out = append(out, *sa)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/service-accounts":
		var req client.ServiceAccountCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		desc := ""
		if req.Description != nil {
			desc = *req.Description
		}
		sa := &client.ServiceAccount{
			ID:          f.nextID("0002"),
			Name:        req.Name,
			Description: desc,
			Owner:       req.Owner,
			CreatedAt:   testCreatedAt,
		}
		f.serviceAccounts[sa.ID] = sa
		writeJSON(w, http.StatusCreated, sa)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/service-accounts/"):
		id := strings.TrimPrefix(p, "/api/v1/service-accounts/")
		if _, ok := f.serviceAccounts[id]; !ok {
			writeProblem(w, http.StatusNotFound, "sa.not_found", "not found")
			return
		}
		delete(f.serviceAccounts, id)
		w.WriteHeader(http.StatusNoContent)

	// API tokens
	case r.Method == http.MethodGet && p == "/api/v1/tokens":
		var out []client.APIToken
		for _, tok := range f.apiTokens {
			out = append(out, *tok)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/tokens":
		var req client.APITokenCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		owner := client.ActorRef{ID: testUserID, Kind: "human", DisplayName: "Household Admin"}
		if req.ServiceAccountID != nil {
			owner = client.ActorRef{ID: *req.ServiceAccountID, Kind: "service", DisplayName: "sa"}
		}
		id := f.nextID("0003")
		tok := &client.APIToken{
			ID:        id,
			Name:      req.Name,
			Prefix:    "spk_1234",
			Owner:     owner,
			Roles:     req.Roles,
			ExpiresAt: req.ExpiresAt,
			Revoked:   false,
		}
		f.apiTokens[id] = tok
		writeJSON(w, http.StatusCreated, client.APITokenCreated{
			APIToken: *tok,
			Token:    fmt.Sprintf("spk_secret_%d", f.seq),
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/tokens/"):
		id := strings.TrimPrefix(p, "/api/v1/tokens/")
		tok, ok := f.apiTokens[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "token.not_found", "not found")
			return
		}
		tok.Revoked = true
		w.WriteHeader(http.StatusNoContent)

	// Role bindings
	case r.Method == http.MethodGet && p == "/api/v1/role-bindings":
		var out []client.RoleBinding
		for _, b := range f.roleBindings {
			out = append(out, *b)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/role-bindings":
		var req client.RoleBindingCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		rb := &client.RoleBinding{
			ID:          f.nextID("0004"),
			SubjectKind: req.SubjectKind,
			SubjectID:   req.SubjectID,
			Role:        req.Role,
			Scope:       req.Scope,
			ExpiresAt:   req.ExpiresAt,
			ReviewDue:   req.ReviewDue,
			CreatedAt:   testCreatedAt,
		}
		f.roleBindings[rb.ID] = rb
		writeJSON(w, http.StatusCreated, rb)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/role-bindings/"):
		id := strings.TrimPrefix(p, "/api/v1/role-bindings/")
		if _, ok := f.roleBindings[id]; !ok {
			writeProblem(w, http.StatusNotFound, "rb.not_found", "not found")
			return
		}
		delete(f.roleBindings, id)
		w.WriteHeader(http.StatusNoContent)

	// Enrollment tokens
	case r.Method == http.MethodGet && p == "/api/v1/enrollment-tokens":
		var out []client.EnrollmentToken
		for _, et := range f.enrollmentTokens {
			out = append(out, *et)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/enrollment-tokens":
		var req client.EnrollmentTokenCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		hostKind := "server"
		if req.HostKind != nil {
			hostKind = *req.HostKind
		}
		avail := "always_on"
		if req.HostAvailability != nil {
			avail = *req.HostAvailability
		}
		mode := "enroll"
		if req.Mode != nil {
			mode = *req.Mode
		}
		reqApproval := false
		if req.RequiresApproval != nil {
			reqApproval = *req.RequiresApproval
		}
		labels := req.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		et := &client.EnrollmentToken{
			ID:               f.nextID("0005"),
			Name:             req.Name,
			AgentKind:        req.AgentKind,
			Labels:           labels,
			HostKind:         hostKind,
			HostAvailability: avail,
			Owner:            req.Owner,
			Mode:             mode,
			RequiresApproval: reqApproval,
			MaxUses:          req.MaxUses,
			ExpiresAt:        req.ExpiresAt,
			Prefix:           "spe_1234",
			Uses:             0,
			Revoked:          false,
			CreatedAt:        testCreatedAt,
		}
		f.enrollmentTokens[et.ID] = et
		writeJSON(w, http.StatusCreated, client.EnrollmentTokenCreated{
			EnrollmentToken: *et,
			Token:           fmt.Sprintf("spe_enroll_%d", f.seq),
			AgentURL:        "https://agents.strataplane.com",
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/enrollment-tokens/"):
		id := strings.TrimPrefix(p, "/api/v1/enrollment-tokens/")
		et, ok := f.enrollmentTokens[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "et.not_found", "not found")
			return
		}
		et.Revoked = true
		w.WriteHeader(http.StatusNoContent)

	// Trust anchors
	case r.Method == http.MethodGet && p == "/api/v1/trust-anchors":
		var out []client.TrustAnchor
		for _, ta := range f.trustAnchors {
			out = append(out, *ta)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/trust-anchors":
		var req client.TrustAnchorCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		hm := "san-dns"
		if req.HostMapping != nil {
			hm = *req.HostMapping
		}
		ta := &client.TrustAnchor{
			ID:          f.nextID("0006"),
			Name:        req.Name,
			CAPEM:       req.CAPEM,
			CRLURL:      req.CRLURL,
			HostMapping: hm,
			Subject:     "CN=Household Root CA",
			NotAfter:    "2036-01-01T00:00:00Z",
		}
		f.trustAnchors[ta.ID] = ta
		writeJSON(w, http.StatusCreated, ta)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/trust-anchors/"):
		id := strings.TrimPrefix(p, "/api/v1/trust-anchors/")
		if _, ok := f.trustAnchors[id]; !ok {
			writeProblem(w, http.StatusNotFound, "ta.not_found", "not found")
			return
		}
		delete(f.trustAnchors, id)
		w.WriteHeader(http.StatusNoContent)

	// Network zones
	case r.Method == http.MethodGet && p == "/api/v1/network-zones":
		var out []client.NetworkZone
		for _, z := range f.networkZones {
			out = append(out, *z)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/network-zones":
		var req client.NetworkZoneCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		z := &client.NetworkZone{
			ID:     f.nextID("0007"),
			CIDR:   req.CIDR,
			Labels: req.Labels,
		}
		f.networkZones[z.ID] = z
		writeJSON(w, http.StatusCreated, z)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/network-zones/"):
		id := strings.TrimPrefix(p, "/api/v1/network-zones/")
		if _, ok := f.networkZones[id]; !ok {
			writeProblem(w, http.StatusNotFound, "zone.not_found", "not found")
			return
		}
		delete(f.networkZones, id)
		w.WriteHeader(http.StatusNoContent)

	// Connections
	case r.Method == http.MethodGet && p == "/api/v1/connections":
		var out []client.Connection
		for _, conn := range f.connections {
			out = append(out, *conn)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/connections":
		var req client.ConnectionCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		cfg := req.Config
		if len(cfg) == 0 {
			cfg = json.RawMessage(`{}`)
		}
		limits := req.Limits
		if len(limits) == 0 {
			limits = json.RawMessage(`{"agents_changed_min":5,"agents_changed_percent":20,"hosts_losing_labels":5,"members_removed":5}`)
		}
		keys := req.LabelKeys
		if keys == nil {
			keys = []string{}
		}
		id := f.nextID("0008")
		credSet := false
		if req.Credential != nil && *req.Credential != "" {
			f.connectionSecrets[id] = *req.Credential
			credSet = true
		}
		conn := &client.Connection{
			ID:            id,
			Name:          req.Name,
			Kind:          req.Kind,
			Config:        cfg,
			CredentialSet: credSet,
			LabelKeys:     keys,
			Limits:        limits,
			Enabled:       true,
			CreatedAt:     testCreatedAt,
			UpdatedAt:     testCreatedAt,
		}
		f.connections[id] = conn
		writeJSON(w, http.StatusCreated, conn)
	case strings.HasPrefix(p, "/api/v1/connections/"):
		id := strings.TrimPrefix(p, "/api/v1/connections/")
		conn, ok := f.connections[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "connection.not_found", "not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, conn)
		case http.MethodPatch:
			if r.Header.Get("Content-Type") != "application/merge-patch+json" {
				writeProblem(w, http.StatusUnsupportedMediaType, "invalid_content_type", "expected application/merge-patch+json")
				return
			}
			var patch map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			if raw, ok := patch["config"]; ok {
				conn.Config = raw
			}
			if raw, ok := patch["limits"]; ok {
				conn.Limits = raw
			}
			if raw, ok := patch["label_keys"]; ok {
				var keys []string
				_ = json.Unmarshal(raw, &keys)
				conn.LabelKeys = keys
			}
			if raw, ok := patch["enabled"]; ok {
				var en bool
				_ = json.Unmarshal(raw, &en)
				conn.Enabled = en
			}
			if raw, ok := patch["credential"]; ok {
				if string(raw) == "null" {
					delete(f.connectionSecrets, id)
					conn.CredentialSet = false
				} else {
					var cred string
					_ = json.Unmarshal(raw, &cred)
					f.connectionSecrets[id] = cred
					conn.CredentialSet = cred != ""
				}
			}
			writeJSON(w, http.StatusOK, conn)
		case http.MethodDelete:
			delete(f.connections, id)
			delete(f.connectionSecrets, id)
			w.WriteHeader(http.StatusNoContent)
		}

	// Audit sinks
	case r.Method == http.MethodGet && p == "/api/v1/audit/sinks":
		var out []client.AuditSink
		for _, s := range f.auditSinks {
			out = append(out, *s)
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	case r.Method == http.MethodPost && p == "/api/v1/audit/sinks":
		var req client.AuditSinkCreate
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		id := f.nextID("0009")
		credSet := false
		if req.Credential != nil && *req.Credential != "" {
			f.auditSinkSecrets[id] = *req.Credential
			credSet = true
		}
		seq := int64(0)
		if req.StartAfterSeq != nil {
			seq = *req.StartAfterSeq
		}
		s := &client.AuditSink{
			ID:            id,
			Kind:          req.Kind,
			Config:        req.Config,
			CredentialSet: credSet,
			CursorSeq:     seq,
			CreatedAt:     testCreatedAt,
		}
		f.auditSinks[id] = s
		writeJSON(w, http.StatusCreated, s)
	case strings.HasPrefix(p, "/api/v1/audit/sinks/"):
		id := strings.TrimPrefix(p, "/api/v1/audit/sinks/")
		s, ok := f.auditSinks[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "sink.not_found", "not found")
			return
		}
		switch r.Method {
		case http.MethodPatch:
			if r.Header.Get("Content-Type") != "application/merge-patch+json" {
				writeProblem(w, http.StatusUnsupportedMediaType, "invalid_content_type", "expected application/merge-patch+json")
				return
			}
			var patch map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			if raw, ok := patch["config"]; ok {
				s.Config = raw
			}
			if raw, ok := patch["credential"]; ok {
				if string(raw) == "null" {
					delete(f.auditSinkSecrets, id)
					s.CredentialSet = false
				} else {
					var cred string
					_ = json.Unmarshal(raw, &cred)
					f.auditSinkSecrets[id] = cred
					s.CredentialSet = cred != ""
				}
			}
			writeJSON(w, http.StatusOK, s)
		case http.MethodDelete:
			delete(f.auditSinks, id)
			delete(f.auditSinkSecrets, id)
			w.WriteHeader(http.StatusNoContent)
		}

	// Assistant providers
	case r.Method == http.MethodGet && p == "/api/v1/assistant/providers":
		w.Header().Set("ETag", f.assistantETag)
		writeJSON(w, http.StatusOK, map[string]any{"items": f.assistantProviders})
	case r.Method == http.MethodPut && p == "/api/v1/assistant/providers":
		if im := r.Header.Get("If-Match"); im != "" && im != f.assistantETag {
			writeProblem(w, http.StatusPreconditionFailed, "etag.mismatch", "stale etag")
			return
		}
		var req struct {
			Items []client.LLMProviderWrite `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		// Keep managed providers; replace tenant ones.
		var next []client.LLMProvider
		for _, p := range f.assistantProviders {
			if p.Managed {
				next = append(next, p)
			}
		}
		for _, wItem := range req.Items {
			if wItem.APIKey != nil {
				f.assistantKeys[wItem.Name] = *wItem.APIKey
			}
			enabled := true
			if wItem.Enabled != nil {
				enabled = *wItem.Enabled
			}
			next = append(next, client.LLMProvider{
				Name:      wItem.Name,
				Kind:      wItem.Kind,
				BaseURL:   wItem.BaseURL,
				APIKeySet: f.assistantKeys[wItem.Name] != "",
				Models:    wItem.Models,
				Enabled:   enabled,
				Managed:   false,
			})
		}
		f.assistantProviders = next
		f.seq++
		f.assistantETag = fmt.Sprintf(`"ap-%d"`, f.seq)
		w.Header().Set("ETag", f.assistantETag)
		writeJSON(w, http.StatusOK, map[string]any{"items": f.assistantProviders})

	// Secrets
	case strings.HasPrefix(p, "/api/v1/secrets/"):
		rest := strings.TrimPrefix(p, "/api/v1/secrets/")
		parts := strings.Split(rest, "/")
		name := parts[0]
		sec, ok := f.secrets[name]
		if !ok {
			writeProblem(w, http.StatusNotFound, "secret.not_found", "not found")
			return
		}
		switch {
		case r.Method == http.MethodGet && len(parts) == 1:
			writeJSON(w, http.StatusOK, sec)
		case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "versions":
			var req client.WriteSecretValueRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeProblem(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			vnum := int32(len(sec.Versions) + 1)
			v := client.SecretVersion{Version: vnum, State: "active", Comment: req.Comment, CreatedAt: testCreatedAt}
			sec.Versions = append(sec.Versions, v)
			sec.CurrentVersion = &vnum
			f.secretValues[name] = append(f.secretValues[name], req.Value)
			writeJSON(w, http.StatusCreated, v)
		case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "versions" && parts[3] == "disable":
			for i := range sec.Versions {
				if fmt.Sprintf("%d", sec.Versions[i].Version) == parts[2] {
					sec.Versions[i].State = "disabled"
				}
			}
			w.WriteHeader(http.StatusOK)
		default:
			writeProblem(w, http.StatusNotFound, "not_found", "unknown secret path")
		}

	// Hosts & Agents
	case r.Method == http.MethodGet && p == "/api/v1/hosts":
		writeJSON(w, http.StatusOK, map[string]any{"total": len(f.hosts), "items": f.hosts, "next_cursor": nil})
	case r.Method == http.MethodGet && p == "/api/v1/agents":
		writeJSON(w, http.StatusOK, map[string]any{"total": len(f.agents), "items": f.agents, "next_cursor": nil})

	default:
		writeProblem(w, http.StatusNotFound, "not_found", fmt.Sprintf("unhandled %s %s", r.Method, p))
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("TF_ACC") != "" {
		for k, v := range map[string]string{
			"TF_ACC_PROVIDER_HOST":      "registry.opentofu.org",
			"TF_ACC_PROVIDER_NAMESPACE": "hashicorp",
		} {
			if os.Getenv(k) == "" {
				_ = os.Setenv(k, v)
			}
		}
	}
	os.Exit(m.Run())
}

func testProviderFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"strataplane": providerserver.NewProtocol6WithError(New("test")()),
	}
}

func providerBlock(endpoint string) string {
	return fmt.Sprintf(`
provider "strataplane" {
  endpoint = %q
  token    = %q
}
`, endpoint, testAPIToken)
}

func TestAccAccessResources(t *testing.T) {
	srv, fake := newFakeStrataplane(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_team" "home" {
  slug         = "household-ops"
  display_name = "Household Ops"
}

resource "strataplane_team_member" "admin" {
  team_id = strataplane_team.home.id
  user_id = %q
}

resource "strataplane_service_account" "ci" {
  name        = "hf40-ci"
  description = "Automated spec sync"
  owner       = strataplane_team.home.slug
}

resource "strataplane_api_token" "ci" {
  name               = "hf40-ci-token"
  service_account_id = strataplane_service_account.ci.id
  roles              = ["author", "operator"]
  rotate_trigger     = "v1"
}

resource "strataplane_role_binding" "owner_author" {
  subject_kind = "user"
  subject_id   = strataplane_service_account.ci.id
  role         = "author"
  scope_owner  = strataplane_team.home.slug
}

resource "strataplane_role_binding" "selector_op" {
  subject_kind        = "team"
  subject_id          = strataplane_team.home.id
  role                = "operator"
  scope_selector_json = jsonencode({ matchLabels = { env = "home" } })
}
`, testUserID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_team.home", "slug", "household-ops"),
					resource.TestCheckResourceAttr("strataplane_team.home", "display_name", "Household Ops"),
					resource.TestCheckResourceAttr("strataplane_team.home", "source", "local"),
					resource.TestCheckResourceAttr("strataplane_service_account.ci", "owner", "household-ops"),
					resource.TestCheckResourceAttrSet("strataplane_api_token.ci", "token"),
					resource.TestCheckResourceAttr("strataplane_api_token.ci", "prefix", "spk_1234"),
					resource.TestCheckResourceAttr("strataplane_role_binding.owner_author", "scope_owner", "household-ops"),
					resource.TestCheckResourceAttr("strataplane_role_binding.owner_author", "scope_tenant", "false"),
				),
			},
			// Update team display_name in place (If-Match ETag) and rotate API token.
			{
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_team" "home" {
  slug         = "household-ops"
  display_name = "Household Operations"
}

resource "strataplane_team_member" "admin" {
  team_id = strataplane_team.home.id
  user_id = %q
}

resource "strataplane_service_account" "ci" {
  name        = "hf40-ci"
  description = "Automated spec sync"
  owner       = strataplane_team.home.slug
}

resource "strataplane_api_token" "ci" {
  name               = "hf40-ci-token"
  service_account_id = strataplane_service_account.ci.id
  roles              = ["author", "operator"]
  rotate_trigger     = "v2"
}

resource "strataplane_role_binding" "owner_author" {
  subject_kind = "user"
  subject_id   = strataplane_service_account.ci.id
  role         = "author"
  scope_owner  = strataplane_team.home.slug
}

resource "strataplane_role_binding" "selector_op" {
  subject_kind        = "team"
  subject_id          = strataplane_team.home.id
  role                = "operator"
  scope_selector_json = jsonencode({ matchLabels = { env = "home" } })
}
`, testUserID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_team.home", "display_name", "Household Operations"),
					resource.TestCheckResourceAttr("strataplane_api_token.ci", "rotate_trigger", "v2"),
				),
			},
			// Import team by slug.
			{
				ResourceName:      "strataplane_team.home",
				ImportState:       true,
				ImportStateId:     "household-ops",
				ImportStateVerify: true,
			},
			// Import team member by <team_id>/<user_id>.
			{
				ResourceName:      "strataplane_team_member.admin",
				ImportState:       true,
				ImportStateVerify: true,
			},
			// Import service account by name.
			{
				ResourceName:      "strataplane_service_account.ci",
				ImportState:       true,
				ImportStateId:     "hf40-ci",
				ImportStateVerify: true,
			},
			// Drift check: revoking API token externally triggers recreation.
			{
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					for _, tok := range fake.apiTokens {
						tok.Revoked = true
					}
				},
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_team" "home" {
  slug         = "household-ops"
  display_name = "Household Operations"
}

resource "strataplane_team_member" "admin" {
  team_id = strataplane_team.home.id
  user_id = %q
}

resource "strataplane_service_account" "ci" {
  name        = "hf40-ci"
  description = "Automated spec sync"
  owner       = strataplane_team.home.slug
}

resource "strataplane_api_token" "ci" {
  name               = "hf40-ci-token"
  service_account_id = strataplane_service_account.ci.id
  roles              = ["author", "operator"]
  rotate_trigger     = "v2"
}

resource "strataplane_role_binding" "owner_author" {
  subject_kind = "user"
  subject_id   = strataplane_service_account.ci.id
  role         = "author"
  scope_owner  = strataplane_team.home.slug
}

resource "strataplane_role_binding" "selector_op" {
  subject_kind        = "team"
  subject_id          = strataplane_team.home.id
  role                = "operator"
  scope_selector_json = jsonencode({ matchLabels = { env = "home" } })
}
`, testUserID),
				Check: resource.TestCheckResourceAttr("strataplane_api_token.ci", "revoked", "false"),
			},
		},
	})
}

func TestAccRoleBindingValidation(t *testing.T) {
	srv, _ := newFakeStrataplane(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_role_binding" "bad" {
  subject_kind = "user"
  subject_id   = %q
  role         = "admin"
  scope_owner  = "admins"
}
`, testUserID),
				ExpectError: regexp.MustCompile("Admin role requires tenant scope"),
			},
		},
	})
}

func TestAccFleetResources(t *testing.T) {
	srv, _ := newFakeStrataplane(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerBlock(srv.URL) + `
resource "strataplane_enrollment_token" "linux_telegraf" {
  name              = "household-linux-telegraf"
  agent_kind        = "telegraf"
  host_kind         = "server"
  host_availability = "always_on"
  owner             = "admins"
  mode              = "enroll"
  requires_approval = false
  labels = {
    platform    = "linux"
    device_role = "homehub"
  }
}

resource "strataplane_trust_anchor" "home_ca" {
  name         = "hf40-client-ca"
  ca_pem       = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
  host_mapping = "san-dns"
}

resource "strataplane_network_zone" "lan" {
  cidr = "192.168.10.0/24"
  labels = {
    zone = "mgmt-lan"
  }
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_enrollment_token.linux_telegraf", "agent_kind", "telegraf"),
					resource.TestCheckResourceAttr("strataplane_enrollment_token.linux_telegraf", "agent_url", "https://agents.strataplane.com"),
					resource.TestCheckResourceAttrSet("strataplane_enrollment_token.linux_telegraf", "token"),
					resource.TestCheckResourceAttr("strataplane_trust_anchor.home_ca", "subject", "CN=Household Root CA"),
					resource.TestCheckResourceAttr("strataplane_network_zone.lan", "cidr", "192.168.10.0/24"),
				),
			},
			{
				ResourceName:      "strataplane_trust_anchor.home_ca",
				ImportState:       true,
				ImportStateId:     "hf40-client-ca",
				ImportStateVerify: true,
			},
			{
				ResourceName:      "strataplane_network_zone.lan",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccIntegrationsAndWriteOnlySecrets(t *testing.T) {
	srv, fake := newFakeStrataplane(t)

	const (
		connSecretV1   = "conn-secret-v1-never-in-state"
		connSecretV2   = "conn-secret-v2-never-in-state"
		sinkSecretV1   = "Bearer sink-v1-never-in-state"
		llmKeyV1       = "llm-key-v1-never-in-state"
		vmIngestPassV1 = "vm-pass-v1-never-in-state"
		vmIngestPassV2 = "vm-pass-v2-never-in-state"
	)

	checkNoPlaintextInState := func(s *terraform.State) error {
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		text := string(raw)
		for _, secret := range []string{connSecretV1, connSecretV2, sinkSecretV1, llmKeyV1, vmIngestPassV1, vmIngestPassV2} {
			if strings.Contains(text, secret) {
				return fmt.Errorf("write-only secret %q leaked into Terraform state", secret)
			}
		}
		return nil
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_connection" "git" {
  name                  = "spec-mirror"
  kind                  = "git"
  config_json           = jsonencode({ url = "https://git.example.com/hf40/spec.git", branch = "main" })
  credential_wo         = %q
  credential_wo_version = 1
  enabled               = true
}

resource "strataplane_audit_sink" "hook" {
  kind                  = "webhook"
  config_json           = jsonencode({ url = "https://audit.example.com/events" })
  credential_wo         = %q
  credential_wo_version = 1
}

resource "strataplane_assistant_providers" "llm" {
  providers_json = jsonencode([
    {
      name     = "ollama-cloud"
      kind     = "openai-compatible"
      base_url = "https://ollama.example.com/v1"
      models   = [{ id = "qwen3-coder" }]
      enabled  = true
    }
  ])
  api_keys_wo = {
    "ollama-cloud" = %q
  }
  api_keys_wo_version = 1
}

resource "strataplane_secret_version" "vm_ingest" {
  secret_name        = "vm_ingest_password"
  value_wo           = %q
  value_wo_version   = 1
  comment            = "initial household ingest secret"
  disable_on_destroy = true
}
`, connSecretV1, sinkSecretV1, llmKeyV1, vmIngestPassV1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_connection.git", "credential_set", "true"),
					resource.TestCheckResourceAttr("strataplane_connection.git", "enabled", "true"),
					resource.TestCheckResourceAttr("strataplane_audit_sink.hook", "credential_set", "true"),
					resource.TestCheckResourceAttr("strataplane_secret_version.vm_ingest", "current_version", "1"),
					resource.TestCheckResourceAttr("strataplane_secret_version.vm_ingest", "owner", "admins"),
					checkNoPlaintextInState,
				),
			},
			// Update connection + rotate write-only secret versions.
			{
				Config: providerBlock(srv.URL) + fmt.Sprintf(`
resource "strataplane_connection" "git" {
  name                  = "spec-mirror"
  kind                  = "git"
  config_json           = jsonencode({ url = "https://git.example.com/hf40/spec.git", branch = "release" })
  credential_wo         = %q
  credential_wo_version = 2
  enabled               = false
}

resource "strataplane_audit_sink" "hook" {
  kind                  = "webhook"
  config_json           = jsonencode({ url = "https://audit.example.com/v2/events" })
  credential_wo         = %q
  credential_wo_version = 1
}

resource "strataplane_assistant_providers" "llm" {
  providers_json = jsonencode([
    {
      name     = "ollama-cloud"
      kind     = "openai-compatible"
      base_url = "https://ollama.example.com/v1"
      models   = [{ id = "qwen3-coder" }]
      enabled  = false
    }
  ])
  api_keys_wo = {
    "ollama-cloud" = %q
  }
  api_keys_wo_version = 1
}

resource "strataplane_secret_version" "vm_ingest" {
  secret_name        = "vm_ingest_password"
  value_wo           = %q
  value_wo_version   = 2
  comment            = "rotated household ingest secret"
  disable_on_destroy = true
}
`, connSecretV2, sinkSecretV1, llmKeyV1, vmIngestPassV2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_connection.git", "enabled", "false"),
					resource.TestCheckResourceAttr("strataplane_secret_version.vm_ingest", "current_version", "2"),
					checkNoPlaintextInState,
					func(_ *terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						// Verify assistant key was preserved when api_keys_wo_version stayed 1.
						if fake.assistantKeys["ollama-cloud"] != llmKeyV1 {
							return fmt.Errorf("expected assistant key preserved, got %q", fake.assistantKeys["ollama-cloud"])
						}
						// Verify rotated secret arrived on server.
						vals := fake.secretValues["vm_ingest_password"]
						if len(vals) != 2 || vals[1] != vmIngestPassV2 {
							return fmt.Errorf("expected 2 secret versions with rotated value, got %d", len(vals))
						}
						return nil
					},
				),
			},
			// Import connection by name.
			{
				ResourceName:            "strataplane_connection.git",
				ImportState:             true,
				ImportStateId:           "spec-mirror",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"credential_wo_version"},
			},
		},
	})
}

func TestAccDataSources(t *testing.T) {
	srv, _ := newFakeStrataplane(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerBlock(srv.URL) + `
data "strataplane_tenant" "this" {}
data "strataplane_users" "all" {}
data "strataplane_hosts" "all" {}
data "strataplane_agents" "all" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.strataplane_tenant.this", "slug", "household"),
					resource.TestCheckResourceAttr("data.strataplane_tenant.this", "agents_limit", "50"),
					resource.TestCheckResourceAttr("data.strataplane_users.all", "users.#", "1"),
					resource.TestCheckResourceAttr("data.strataplane_users.all", "users.0.display_name", "Household Admin"),
					resource.TestCheckResourceAttr("data.strataplane_hosts.all", "hosts.#", "1"),
					resource.TestCheckResourceAttr("data.strataplane_hosts.all", "hosts.0.name", "halo"),
					resource.TestCheckResourceAttr("data.strataplane_agents.all", "agents.#", "1"),
					resource.TestCheckResourceAttr("data.strataplane_agents.all", "agents.0.kind", "telegraf"),
				),
			},
		},
	})
}
