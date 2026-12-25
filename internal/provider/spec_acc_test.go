package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

const testApproverToken = "spk_test_second_human_admin"

type fakeSpecServer struct {
	mu           sync.Mutex
	revision     int64
	csSeq        int64
	opSeq        int64
	files        map[string]string
	changeSets   map[string]*fakeChangeSet
	ops          map[string]*client.Operation
	stagedValues map[string]string
	fourEyes     bool
}

type fakeChangeSet struct {
	cs       client.ChangeSet
	overlay  map[string]*string
	staged   map[string]string
	approved bool
	author   string
}

// canonicalizeSpecTOML mimics Strataplane's server-side TOML canonicalization:
// strips comment-only lines and normalizes blank lines + trailing newline.
func canonicalizeSpecTOML(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		kept = append(kept, trim)
	}
	return strings.Join(kept, "\n") + "\n"
}

func specHash(canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

func inferSpecMeta(path, content string) (kind, name, owner string, agentKind *string) {
	owner = "admins"
	switch {
	case strings.HasPrefix(path, "layers/"):
		kind = "Layer"
		ak := "telegraf"
		agentKind = &ak
	case strings.HasPrefix(path, "routes/"):
		kind = "Route"
		ak := "telegraf"
		agentKind = &ak
	case strings.HasPrefix(path, "secrets/"):
		kind = "Secret"
	case strings.HasPrefix(path, "settings/"):
		kind = "Settings"
	case strings.HasPrefix(path, "policies/"):
		kind = "ApprovalPolicy"
	default:
		kind = "Layer"
	}
	base := path[strings.LastIndex(path, "/")+1:]
	name = strings.TrimSuffix(base, ".toml")
	for _, line := range strings.Split(content, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "name = ") {
			name = strings.Trim(strings.TrimPrefix(trim, "name = "), "\"")
		}
		if strings.HasPrefix(trim, "owner = ") {
			owner = strings.Trim(strings.TrimPrefix(trim, "owner = "), "\"")
		}
	}
	return kind, name, owner, agentKind
}

func newFakeSpecServer(t *testing.T, initial map[string]string) (*httptest.Server, *fakeSpecServer) {
	t.Helper()
	f := &fakeSpecServer{
		revision:     1,
		files:        map[string]string{},
		changeSets:   map[string]*fakeChangeSet{},
		ops:          map[string]*client.Operation{},
		stagedValues: map[string]string{},
	}
	for p, content := range initial {
		f.files[p] = canonicalizeSpecTOML(content)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+testAPIToken && auth != "Bearer "+testApproverToken {
			writeProblem(w, http.StatusUnauthorized, "auth.unauthorized", "missing or invalid token")
			return
		}
		actor := "author"
		if auth == "Bearer "+testApproverToken {
			actor = "approver"
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		p := r.URL.Path
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/spec/revisions/") && strings.HasSuffix(p, "/files"):
			q := r.URL.Query()
			includeContent := q.Get("include_content") == "true" || q.Get("path") != ""
			paths := make([]string, 0, len(f.files))
			for fp := range f.files {
				paths = append(paths, fp)
			}
			sort.Strings(paths)

			items := make([]client.SpecFile, 0, len(paths))
			for _, fp := range paths {
				body := f.files[fp]
				kind, name, owner, agentKind := inferSpecMeta(fp, body)
				if want := q.Get("path"); want != "" && fp != want {
					continue
				}
				if want := q.Get("prefix"); want != "" && !strings.HasPrefix(fp, want) {
					continue
				}
				if want := q.Get("kind"); want != "" && kind != want {
					continue
				}
				if want := q.Get("owner"); want != "" && owner != want {
					continue
				}
				if want := q.Get("agent_kind"); want != "" && (agentKind == nil || *agentKind != want) {
					continue
				}
				sf := client.SpecFile{
					Path:      fp,
					Hash:      specHash(body),
					Size:      int64(len(body)),
					Kind:      kind,
					Name:      name,
					Owner:     owner,
					AgentKind: agentKind,
				}
				if includeContent {
					c := body
					sf.Content = &c
				}
				items = append(items, sf)
			}
			if q.Get("path") != "" && len(items) == 0 {
				writeProblem(w, http.StatusNotFound, "not_found", "file not found")
				return
			}
			writeJSON(w, http.StatusOK, client.RevisionFiles{Revision: f.revision, Items: items})

		case r.Method == http.MethodPost && p == "/api/v1/change-sets":
			var req client.ChangeSetCreate
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeProblem(w, http.StatusBadRequest, "invalid_body", err.Error())
				return
			}
			f.csSeq++
			id := fmt.Sprintf("01a28f00-0000-7000-8000-%012d", f.csSeq)
			overlay := map[string]*string{}
			for _, ch := range req.Changes {
				if ch.Content == nil {
					if _, exists := f.files[ch.Path]; exists {
						overlay[ch.Path] = nil
					}
					continue
				}
				canon := canonicalizeSpecTOML(*ch.Content)
				if cur, exists := f.files[ch.Path]; exists && cur == canon {
					continue
				}
				c := canon
				overlay[ch.Path] = &c
			}
			fc := &fakeChangeSet{
				cs: client.ChangeSet{
					ID:           id,
					Number:       f.csSeq,
					Title:        req.Title,
					Description:  req.Description,
					ExternalRef:  req.ExternalRef,
					State:        "draft",
					BaseRevision: f.revision,
					Digest:       fmt.Sprintf("digest-%d", f.csSeq),
					FilesChanged: len(overlay),
				},
				overlay: overlay,
				staged:  map[string]string{},
				author:  actor,
			}
			f.changeSets[id] = fc
			writeJSON(w, http.StatusCreated, fc.cs)

		case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/change-sets/") && strings.HasSuffix(p, "/secrets"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/secrets")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			items := []client.ChangeSetSecret{}
			for fp, body := range fc.overlay {
				if body == nil || !strings.HasPrefix(fp, "secrets/") {
					continue
				}
				if _, existed := f.files[fp]; existed {
					continue
				}
				_, name, owner, _ := inferSpecMeta(fp, *body)
				items = append(items, client.ChangeSetSecret{Name: name, Owner: owner})
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items})

		case r.Method == http.MethodPut && strings.Contains(p, "/secrets/"):
			rest := strings.TrimPrefix(p, "/api/v1/change-sets/")
			id, name, _ := strings.Cut(rest, "/secrets/")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			var req client.StageSecretRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			fc.staged[name] = req.Value
			writeJSON(w, http.StatusOK, map[string]any{"name": name, "owner": "admins"})

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/quick-merge"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/quick-merge")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			if fc.requiresReview() {
				writeProblem(w, http.StatusConflict, "change_set.review_required", "settings/ or policies/ changes require admin review")
				return
			}
			f.mergeFakeChangeSet(w, fc)

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/validate"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/validate")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			f.opSeq++
			opID := fmt.Sprintf("01a28f00-0000-7000-9000-%012d", f.opSeq)
			op := &client.Operation{ID: opID, Kind: "change_set.validate", ObjectID: id, State: "succeeded"}
			f.ops[opID] = op
			fc.cs.Validated = true
			fc.cs.Validation = &client.ValidationResult{OK: true}
			writeJSON(w, http.StatusAccepted, op)

		case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/operations/"):
			opID := strings.TrimPrefix(p, "/api/v1/operations/")
			op, ok := f.ops[opID]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "operation not found")
				return
			}
			writeJSON(w, http.StatusOK, op)

		case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/change-sets/") && !strings.Contains(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/"):
			id := strings.TrimPrefix(p, "/api/v1/change-sets/")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			writeJSON(w, http.StatusOK, fc.cs)

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/submit"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/submit")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			fc.cs.State = "in_review"
			if fc.requiresReview() {
				fc.cs.Requirements = []client.ApprovalRequirement{{
					Kind:      "admin",
					Rule:      "admin approval for policies/ and settings/",
					FourEyes:  f.fourEyes,
					Satisfied: false,
				}}
			} else {
				fc.cs.Approved = true
			}
			writeJSON(w, http.StatusOK, fc.cs)

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/reviews"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/reviews")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			if f.fourEyes && actor == fc.author {
				writeProblem(w, http.StatusForbidden, "authz.denied", "four eyes: the author cannot approve")
				return
			}
			fc.approved = true
			fc.cs.Approved = true
			for i := range fc.cs.Requirements {
				fc.cs.Requirements[i].Satisfied = true
			}
			writeJSON(w, http.StatusCreated, client.Review{ID: "rev-1", Decision: "approve", Digest: fc.cs.Digest, Current: true})

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/merge"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/merge")
			fc, ok := f.changeSets[id]
			if !ok {
				writeProblem(w, http.StatusNotFound, "not_found", "change set not found")
				return
			}
			if !fc.cs.Approved {
				writeProblem(w, http.StatusConflict, "change_set.not_approved", "change set not approved")
				return
			}
			f.mergeFakeChangeSet(w, fc)

		case r.Method == http.MethodPost && strings.HasSuffix(p, "/close"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/change-sets/"), "/close")
			if fc, ok := f.changeSets[id]; ok {
				fc.cs.State = "closed"
			}
			w.WriteHeader(http.StatusNoContent)

		default:
			writeProblem(w, http.StatusNotFound, "not_found", "unhandled mock route "+r.Method+" "+p)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func (fc *fakeChangeSet) requiresReview() bool {
	for fp := range fc.overlay {
		if strings.HasPrefix(fp, "settings/") || strings.HasPrefix(fp, "policies/") {
			return true
		}
	}
	return false
}

func (f *fakeSpecServer) mergeFakeChangeSet(w http.ResponseWriter, fc *fakeChangeSet) {
	f.revision++
	for fp, body := range fc.overlay {
		if body == nil {
			delete(f.files, fp)
		} else {
			f.files[fp] = *body
		}
	}
	for k, v := range fc.staged {
		f.stagedValues[k] = v
	}
	fc.cs.State = "merged"
	rev := f.revision
	fc.cs.MergedRevision = &rev
	writeJSON(w, http.StatusOK, client.Merged{Revision: f.revision})
}

func TestAccSpecBundle_LifecycleDriftApprovalAndSecrets(t *testing.T) {
	srv, fake := newFakeSpecServer(t, map[string]string{
		"layers/existing-unmanaged.toml": "kind = \"Layer\"\n[metadata]\nname = \"existing\"\nowner = \"admins\"\n",
	})
	fake.fourEyes = true

	// Note comments & blank lines: server canonicalizes these away, and the
	// provider must NOT show spurious diffs on re-plan.
	layerV1 := "# Managed by OpenTofu\nkind = \"Layer\"\n\n[metadata]\nname = \"telegraf-system\"\nowner = \"admins\"\n"
	layerV2 := "# Managed by OpenTofu (v2)\nkind = \"Layer\"\n[metadata]\nname = \"telegraf-system\"\nowner = \"admins\"\nprecedence = 20\n"
	secretSpec := "kind = \"Secret\"\n[metadata]\nname = \"vm_token\"\nowner = \"admins\"\n"
	settingsSpec := "kind = \"Settings\"\n[metadata]\nname = \"telegraf\"\nowner = \"admins\"\n"

	providerCfg := fmt.Sprintf(`
provider "strataplane" {
  endpoint       = %q
  token          = %q
  approver_token = %q
}
`, srv.URL, testAPIToken, testApproverToken)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				// Create bundle including settings/ (triggers review + four-eyes approver_token)
				// and a new Secret with staged_secrets_wo (must never appear in state).
				Config: providerCfg + fmt.Sprintf(`
resource "strataplane_spec_bundle" "household" {
  title = "Household specs"

  files = {
    "layers/telegraf-system.toml" = %q
    "secrets/vm_token.toml"       = %q
    "settings/telegraf.toml"      = %q
  }

  staged_secrets_wo = {
    "vm_token" = "plaintext-secret-must-not-enter-state"
  }
  staged_secrets_wo_version = 1
}

data "strataplane_spec_files" "all" {
  include_content = true
  depends_on      = [strataplane_spec_bundle.household]
}
`, layerV1, secretSpec, settingsSpec),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_spec_bundle.household", "revision", "2"),
					resource.TestCheckResourceAttr("strataplane_spec_bundle.household", "last_change_set_number", "1"),
					resource.TestCheckResourceAttr("strataplane_spec_bundle.household", "file_hashes.%", "3"),
					resource.TestCheckResourceAttr("data.strataplane_spec_files.all", "resolved_revision", "2"),
					// 3 managed + 1 pre-existing unmanaged file preserved (authoritative=false).
					resource.TestCheckResourceAttr("data.strataplane_spec_files.all", "files.#", "4"),
					func(s *terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						if got := fake.stagedValues["vm_token"]; got != "plaintext-secret-must-not-enter-state" {
							return fmt.Errorf("expected staged secret value on server, got %q", got)
						}
						if _, ok := fake.files["layers/existing-unmanaged.toml"]; !ok {
							return fmt.Errorf("non-authoritative bundle deleted unmanaged file")
						}
						// Verify write-only secret did not enter Terraform state.
						raw, _ := json.Marshal(s)
						if strings.Contains(string(raw), "plaintext-secret-must-not-enter-state") {
							return fmt.Errorf("write-only secret leaked into state")
						}
						return nil
					},
				),
			},
			{
				// Simulate external drift on server and verify plan detects it and restores HCL.
				PreConfig: func() {
					fake.mu.Lock()
					fake.files["layers/telegraf-system.toml"] = canonicalizeSpecTOML("kind = \"Layer\"\n[metadata]\nname = \"telegraf-system\"\nowner = \"admins\"\nprecedence = 999\n")
					fake.revision++
					fake.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "strataplane_spec_bundle" "household" {
  title = "Household specs"

  files = {
    "layers/telegraf-system.toml" = %q
    "secrets/vm_token.toml"       = %q
  }
}
`, layerV2, secretSpec),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_spec_bundle.household", "file_hashes.%", "2"),
					func(*terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						if _, exists := fake.files["settings/telegraf.toml"]; exists {
							return fmt.Errorf("removed file settings/telegraf.toml was not deleted")
						}
						if !strings.Contains(fake.files["layers/telegraf-system.toml"], "precedence = 20") {
							return fmt.Errorf("expected layer updated to precedence = 20, got %q", fake.files["layers/telegraf-system.toml"])
						}
						return nil
					},
				),
			},
		},
	})

	// After destroy, managed files are deleted while unmanaged file remains.
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, exists := fake.files["layers/telegraf-system.toml"]; exists {
		t.Fatal("expected managed layer to be deleted on destroy")
	}
	if _, exists := fake.files["layers/existing-unmanaged.toml"]; !exists {
		t.Fatal("expected unmanaged file to survive bundle destroy")
	}
}

func TestAccSpecFile_LifecycleImportAndValidation(t *testing.T) {
	srv, fake := newFakeSpecServer(t, nil)

	layerV1 := "# comment\nkind = \"Layer\"\n[metadata]\nname = \"linux-base\"\nowner = \"admins\"\n"
	layerV2 := "kind = \"Layer\"\n[metadata]\nname = \"linux-base\"\nowner = \"admins\"\nprecedence = 15\n"

	providerCfg := fmt.Sprintf(`
provider "strataplane" {
  endpoint = %q
  token    = %q
}
`, srv.URL, testAPIToken)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "strataplane_spec_file" "base" {
  path    = "layers/linux-base.toml"
  content = %q
}
`, layerV1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "path", "layers/linux-base.toml"),
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "kind", "Layer"),
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "name", "linux-base"),
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "owner", "admins"),
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "revision", "2"),
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "strataplane_spec_file" "base" {
  path    = "layers/linux-base.toml"
  content = %q
}
`, layerV2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_spec_file.base", "revision", "3"),
				),
			},
			{
				ResourceName:                         "strataplane_spec_file.base",
				ImportState:                          true,
				ImportStateId:                        "layers/linux-base.toml",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "path",
				ImportStateVerifyIgnore:              []string{"last_change_set_number"},
			},
		},
	})

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, exists := fake.files["layers/linux-base.toml"]; exists {
		t.Fatal("expected spec file to be deleted on destroy")
	}
}

func TestAccSpecFile_PathValidation(t *testing.T) {
	srv, _ := newFakeSpecServer(t, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "strataplane" {
  endpoint = %q
  token    = %q
}
resource "strataplane_spec_file" "bad" {
  path    = "/etc/passwd"
  content = "invalid"
}
`, srv.URL, testAPIToken),
				ExpectError: regexp.MustCompile(`Invalid spec path`),
			},
		},
	})
}

func TestAccSpecBundle_AuthoritativeAndKeepOnDestroy(t *testing.T) {
	srv, fake := newFakeSpecServer(t, map[string]string{
		"layers/stale.toml": "kind = \"Layer\"\n[metadata]\nname = \"stale\"\nowner = \"admins\"\n",
	})
	keepLayer := "kind = \"Layer\"\n[metadata]\nname = \"keep\"\nowner = \"admins\"\n"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "strataplane" {
  endpoint = %q
  token    = %q
}
resource "strataplane_spec_bundle" "auth" {
  authoritative     = true
  delete_on_destroy = false
  files = {
    "layers/keep.toml" = %q
  }
}
`, srv.URL, testAPIToken, keepLayer),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("strataplane_spec_bundle.auth", "id", "authoritative"),
					resource.TestCheckResourceAttr("strataplane_spec_bundle.auth", "file_hashes.%", "1"),
					func(*terraform.State) error {
						fake.mu.Lock()
						defer fake.mu.Unlock()
						if _, ok := fake.files["layers/stale.toml"]; ok {
							return fmt.Errorf("authoritative bundle did not delete stale.toml")
						}
						if _, ok := fake.files["layers/keep.toml"]; !ok {
							return fmt.Errorf("authoritative bundle did not create keep.toml")
						}
						return nil
					},
				),
			},
		},
	})

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, ok := fake.files["layers/keep.toml"]; !ok {
		t.Fatal("delete_on_destroy=false unexpectedly deleted layers/keep.toml")
	}
}
