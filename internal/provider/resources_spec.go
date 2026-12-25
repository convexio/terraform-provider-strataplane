package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

// ---------------------------------------------------------------------------
// Path validation helper
// ---------------------------------------------------------------------------

type specPathValidator struct{}

func (v specPathValidator) Description(_ context.Context) string {
	return "value must be a relative Strataplane spec path ending in .toml (e.g. layers/telegraf-system.toml)"
}

func (v specPathValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v specPathValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	p := req.ConfigValue.ValueString()
	if !isValidSpecPath(p) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid spec path",
			fmt.Sprintf("Spec path %q must be a clean relative path containing at least one directory segment and ending in .toml (for example `layers/telegraf-system.toml`).", p))
	}
}

func isValidSpecPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || !strings.HasSuffix(p, ".toml") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) < 2 {
		return false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func randomBundleID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "bundle-" + hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// strataplane_spec_bundle
// ---------------------------------------------------------------------------

var (
	_ resource.Resource                = &specBundleResource{}
	_ resource.ResourceWithImportState = &specBundleResource{}
)

type specBundleResource struct{ c *client.Client }

func newSpecBundleResource() resource.Resource { return &specBundleResource{} }

type specBundleModel struct {
	ID                     types.String `tfsdk:"id"`
	Files                  types.Map    `tfsdk:"files"`
	Title                  types.String `tfsdk:"title"`
	Description            types.String `tfsdk:"description"`
	ExternalRef            types.String `tfsdk:"external_ref"`
	Authoritative          types.Bool   `tfsdk:"authoritative"`
	StartRollout           types.Bool   `tfsdk:"start_rollout"`
	DeleteOnDestroy        types.Bool   `tfsdk:"delete_on_destroy"`
	StagedSecretsWO        types.Map    `tfsdk:"staged_secrets_wo"`
	StagedSecretsWOVersion types.Int64  `tfsdk:"staged_secrets_wo_version"`
	Revision               types.Int64  `tfsdk:"revision"`
	LastChangeSetNumber    types.Int64  `tfsdk:"last_change_set_number"`
	FileHashes             types.Map    `tfsdk:"file_hashes"`
}

func (r *specBundleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_spec_bundle"
}

func (r *specBundleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a cohesive set of Strataplane TOML spec files atomically through native ChangeSets, preserving L0–L3 validation, immutable revisions, approval policies, and rollouts.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Bundle state identifier.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"files": schema.MapAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Map of spec tree paths (for example `layers/telegraf-system.toml`, `routes/vm.toml`, `secrets/vm.toml`, `settings/telegraf.toml`) to TOML content. All changes in the map are submitted in a single atomic ChangeSet.",
				Validators: []validator.Map{
					mapvalidator.KeysAre(specPathValidator{}),
				},
			},
			"title": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("OpenTofu spec bundle"),
				Description: "Title applied to ChangeSets created by this resource.",
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Description applied to ChangeSets created by this resource.",
			},
			"external_ref": schema.StringAttribute{
				Optional:    true,
				Description: "Optional external ticket or change reference (1–200 characters) attached to ChangeSets; satisfies ApprovalPolicy `external_ref` rules.",
				Validators:  []validator.String{stringvalidator.LengthBetween(1, 200)},
			},
			"authoritative": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "When `false` (default), only paths declared in `files` (and paths removed from `files`) are modified; unrelated files created in UI/CLI are untouched. When `true`, any spec file in the tenant absent from `files` is deleted so the entire tenant spec tree matches `files`.",
			},
			"start_rollout": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether merging a ChangeSet immediately starts rollouts for affected agent kinds (default `true`).",
			},
			"delete_on_destroy": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether destroying this resource deletes its managed spec files from Strataplane (default `true`). Set `false` to remove from OpenTofu state without deleting live specs.",
			},
			"staged_secrets_wo": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only map of Secret object `metadata.name` to initial plaintext value, staged on the ChangeSet when new `secrets/*.toml` files are added (never stored in state or plans). Existing Secrets are skipped; use `strataplane_secret_version` for subsequent rotations.",
			},
			"staged_secrets_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Optional trigger integer paired with `staged_secrets_wo`.",
			},
			"revision": schema.Int64Attribute{
				Computed:    true,
				Description: "Latest Strataplane spec revision observed for this bundle.",
			},
			"last_change_set_number": schema.Int64Attribute{
				Computed:    true,
				Description: "Numeric ChangeSet number (`CS-<n>`) of the last merge performed by this resource, or null when adopted without changes.",
			},
			"file_hashes": schema.MapAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "Server-computed canonical SHA-256 hex digest of each managed file at the last apply/read; used to detect external drift while tolerating comments or non-canonical TOML formatting in configuration.",
			},
		},
	}
}

func (r *specBundleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *specBundleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg specBundleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	planFiles := stringMapToGo(ctx, plan.Files, &resp.Diagnostics)
	stagedSecrets := stringMapToGo(ctx, cfg.StagedSecretsWO, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	changes := make([]client.FileChange, 0, len(planFiles))
	for p, content := range planFiles {
		c := content
		changes = append(changes, client.FileChange{Path: p, Content: &c})
	}
	if plan.Authoritative.ValueBool() {
		existing, err := r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{})
		if err != nil {
			resp.Diagnostics.AddError("List existing spec files failed", err.Error())
			return
		}
		for _, f := range existing.Items {
			if _, keep := planFiles[f.Path]; !keep {
				changes = append(changes, client.FileChange{Path: f.Path, Content: nil})
			}
		}
	}

	var applied *client.ApplySpecResult
	if len(changes) > 0 {
		var err error
		applied, err = r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
			Title:         plan.Title.ValueString(),
			Description:   plan.Description.ValueString(),
			ExternalRef:   optionalStringPtr(plan.ExternalRef),
			Changes:       changes,
			StagedSecrets: stagedSecrets,
			StartRollout:  plan.StartRollout.ValueBool(),
		})
		if err != nil {
			resp.Diagnostics.AddError("Apply spec bundle failed", err.Error())
			return
		}
	}

	latest, err := r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{})
	if err != nil {
		resp.Diagnostics.AddError("Read spec revision after apply failed", err.Error())
		return
	}
	hashes := make(map[string]string, len(planFiles))
	remoteByPath := make(map[string]client.SpecFile, len(latest.Items))
	for _, f := range latest.Items {
		remoteByPath[f.Path] = f
	}
	for p := range planFiles {
		if rf, ok := remoteByPath[p]; ok {
			hashes[p] = rf.Hash
		}
	}

	if plan.Authoritative.ValueBool() {
		plan.ID = types.StringValue("authoritative")
	} else {
		plan.ID = types.StringValue(randomBundleID())
	}
	plan.StagedSecretsWO = types.MapNull(types.StringType)
	plan.Revision = types.Int64Value(latest.Revision)
	if applied != nil && !applied.NoOp && applied.ChangeSetNumber > 0 {
		plan.Revision = types.Int64Value(applied.Revision)
		plan.LastChangeSetNumber = types.Int64Value(applied.ChangeSetNumber)
	} else {
		plan.LastChangeSetNumber = types.Int64Null()
	}
	plan.FileHashes = goMapToStringMap(ctx, hashes, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *specBundleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state specBundleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	latest, err := r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{IncludeContent: true})
	if err != nil {
		resp.Diagnostics.AddError("Read spec bundle failed", err.Error())
		return
	}

	stateFiles := stringMapToGo(ctx, state.Files, &resp.Diagnostics)
	stateHashes := stringMapToGo(ctx, state.FileHashes, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	remoteByPath := make(map[string]client.SpecFile, len(latest.Items))
	for _, f := range latest.Items {
		remoteByPath[f.Path] = f
	}

	updatedFiles := make(map[string]string, len(stateFiles))
	updatedHashes := make(map[string]string, len(stateFiles))

	for p, priorContent := range stateFiles {
		rf, exists := remoteByPath[p]
		if !exists {
			// File was deleted externally: omit from state so plan re-creates it.
			continue
		}
		priorHash, hasHash := stateHashes[p]
		if hasHash && priorHash == rf.Hash && priorContent != "" {
			// Canonical server hash matches last applied hash: preserve configured TOML.
			updatedFiles[p] = priorContent
		} else if rf.Content != nil {
			// External drift or fresh import: record canonical remote content so plan shows diff.
			updatedFiles[p] = *rf.Content
		}
		updatedHashes[p] = rf.Hash
	}

	if state.Authoritative.ValueBool() {
		for p, rf := range remoteByPath {
			if _, tracked := updatedFiles[p]; !tracked && rf.Content != nil {
				updatedFiles[p] = *rf.Content
				updatedHashes[p] = rf.Hash
			}
		}
	}

	state.Files = goMapToStringMap(ctx, updatedFiles, &resp.Diagnostics)
	state.FileHashes = goMapToStringMap(ctx, updatedHashes, &resp.Diagnostics)
	state.StagedSecretsWO = types.MapNull(types.StringType)
	state.Revision = types.Int64Value(latest.Revision)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *specBundleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, cfg specBundleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	planFiles := stringMapToGo(ctx, plan.Files, &resp.Diagnostics)
	stateFiles := stringMapToGo(ctx, state.Files, &resp.Diagnostics)
	stateHashes := stringMapToGo(ctx, state.FileHashes, &resp.Diagnostics)
	stagedSecrets := stringMapToGo(ctx, cfg.StagedSecretsWO, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	latest, err := r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{})
	if err != nil {
		resp.Diagnostics.AddError("List current spec files failed", err.Error())
		return
	}
	remoteByPath := make(map[string]client.SpecFile, len(latest.Items))
	for _, f := range latest.Items {
		remoteByPath[f.Path] = f
	}

	changes := make([]client.FileChange, 0)
	// Upsert added or modified files (or files whose remote hash drifted).
	for p, desired := range planFiles {
		priorContent, hadPrior := stateFiles[p]
		rf, existsRemotely := remoteByPath[p]
		priorHash := stateHashes[p]
		if !hadPrior || !existsRemotely || priorContent != desired || priorHash != rf.Hash {
			c := desired
			changes = append(changes, client.FileChange{Path: p, Content: &c})
		}
	}
	// Delete files removed from the bundle that still exist remotely.
	for p := range stateFiles {
		if _, keep := planFiles[p]; !keep {
			if _, existsRemotely := remoteByPath[p]; existsRemotely {
				changes = append(changes, client.FileChange{Path: p, Content: nil})
			}
		}
	}
	// Authoritative mode also deletes any untracked remote files.
	if plan.Authoritative.ValueBool() {
		seen := make(map[string]struct{}, len(changes))
		for _, ch := range changes {
			seen[ch.Path] = struct{}{}
		}
		for p := range remoteByPath {
			if _, keep := planFiles[p]; !keep {
				if _, already := seen[p]; !already {
					changes = append(changes, client.FileChange{Path: p, Content: nil})
				}
			}
		}
	}

	var applied *client.ApplySpecResult
	if len(changes) > 0 {
		applied, err = r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
			Title:         plan.Title.ValueString(),
			Description:   plan.Description.ValueString(),
			ExternalRef:   optionalStringPtr(plan.ExternalRef),
			Changes:       changes,
			StagedSecrets: stagedSecrets,
			StartRollout:  plan.StartRollout.ValueBool(),
		})
		if err != nil {
			resp.Diagnostics.AddError("Update spec bundle failed", err.Error())
			return
		}
		latest, err = r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{})
		if err != nil {
			resp.Diagnostics.AddError("Read spec revision after update failed", err.Error())
			return
		}
		remoteByPath = make(map[string]client.SpecFile, len(latest.Items))
		for _, f := range latest.Items {
			remoteByPath[f.Path] = f
		}
	}

	hashes := make(map[string]string, len(planFiles))
	for p := range planFiles {
		if rf, ok := remoteByPath[p]; ok {
			hashes[p] = rf.Hash
		}
	}

	plan.ID = state.ID
	plan.StagedSecretsWO = types.MapNull(types.StringType)
	plan.Revision = types.Int64Value(latest.Revision)
	if applied != nil && !applied.NoOp && applied.ChangeSetNumber > 0 {
		plan.Revision = types.Int64Value(applied.Revision)
		plan.LastChangeSetNumber = types.Int64Value(applied.ChangeSetNumber)
	} else {
		plan.LastChangeSetNumber = state.LastChangeSetNumber
	}
	plan.FileHashes = goMapToStringMap(ctx, hashes, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *specBundleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state specBundleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !state.DeleteOnDestroy.ValueBool() {
		return
	}
	stateFiles := stringMapToGo(ctx, state.Files, &resp.Diagnostics)
	if resp.Diagnostics.HasError() || len(stateFiles) == 0 {
		return
	}

	latest, err := r.c.ListSpecFiles(ctx, "latest", client.SpecFilesFilter{})
	if err != nil {
		resp.Diagnostics.AddError("List spec files before destroy failed", err.Error())
		return
	}
	remoteByPath := make(map[string]struct{}, len(latest.Items))
	for _, f := range latest.Items {
		remoteByPath[f.Path] = struct{}{}
	}

	changes := make([]client.FileChange, 0, len(stateFiles))
	for p := range stateFiles {
		if _, exists := remoteByPath[p]; exists {
			changes = append(changes, client.FileChange{Path: p, Content: nil})
		}
	}
	if len(changes) == 0 {
		return
	}
	title := state.Title.ValueString()
	if title == "" {
		title = "OpenTofu destroy spec bundle"
	} else {
		title = "Destroy: " + title
	}
	if _, err := r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
		Title:        title,
		Description:  state.Description.ValueString(),
		ExternalRef:  optionalStringPtr(state.ExternalRef),
		Changes:      changes,
		StartRollout: state.StartRollout.ValueBool(),
	}); err != nil {
		resp.Diagnostics.AddError("Destroy spec bundle failed", err.Error())
	}
}

// ImportState supports either:
//   - "authoritative": imports the entire current spec tree with authoritative = true
//   - "path1.toml,path2.toml": imports the listed spec paths with authoritative = false
func (r *specBundleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	if raw == "" {
		resp.Diagnostics.AddError("Invalid import ID", "Use `authoritative` to import the full spec tree, or a comma-separated list of spec paths (for example `layers/a.toml,routes/b.toml`).")
		return
	}
	if raw == "authoritative" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), "authoritative")...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("authoritative"), true)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("files"), map[string]string{})...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("file_hashes"), map[string]string{})...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("start_rollout"), true)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("delete_on_destroy"), true)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("title"), "OpenTofu spec bundle")...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("description"), "")...)
		return
	}

	parts := strings.Split(raw, ",")
	seed := make(map[string]string, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if !isValidSpecPath(p) {
			resp.Diagnostics.AddError("Invalid import spec path", fmt.Sprintf("Import path %q is not a valid Strataplane spec path.", p))
			return
		}
		seed[p] = ""
	}
	keys := make([]string, 0, len(seed))
	for k := range seed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), randomBundleID())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("authoritative"), false)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("files"), seed)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("file_hashes"), map[string]string{})...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("start_rollout"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("delete_on_destroy"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("title"), "OpenTofu spec bundle")...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("description"), "")...)
}

// ---------------------------------------------------------------------------
// strataplane_spec_file
// ---------------------------------------------------------------------------

var (
	_ resource.Resource                = &specFileResource{}
	_ resource.ResourceWithImportState = &specFileResource{}
)

type specFileResource struct{ c *client.Client }

func newSpecFileResource() resource.Resource { return &specFileResource{} }

type specFileModel struct {
	Path                       types.String `tfsdk:"path"`
	Content                    types.String `tfsdk:"content"`
	Title                      types.String `tfsdk:"title"`
	Description                types.String `tfsdk:"description"`
	ExternalRef                types.String `tfsdk:"external_ref"`
	StartRollout               types.Bool   `tfsdk:"start_rollout"`
	DeleteOnDestroy            types.Bool   `tfsdk:"delete_on_destroy"`
	StagedSecretName           types.String `tfsdk:"staged_secret_name"`
	StagedSecretValueWO        types.String `tfsdk:"staged_secret_value_wo"`
	StagedSecretValueWOVersion types.Int64  `tfsdk:"staged_secret_value_wo_version"`
	Hash                       types.String `tfsdk:"hash"`
	Kind                       types.String `tfsdk:"kind"`
	Name                       types.String `tfsdk:"name"`
	Owner                      types.String `tfsdk:"owner"`
	Revision                   types.Int64  `tfsdk:"revision"`
	LastChangeSetNumber        types.Int64  `tfsdk:"last_change_set_number"`
}

func (r *specFileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_spec_file"
}

func (r *specFileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a single Strataplane TOML spec file through native ChangeSets. For files with cross-file references (such as Layer -> Route -> Secret), prefer `strataplane_spec_bundle` so all related files validate and merge atomically.",
		Attributes: map[string]schema.Attribute{
			"path": schema.StringAttribute{
				Required:      true,
				Description:   "Relative spec tree path (for example `layers/telegraf-system.toml`). Changing the path replaces the resource.",
				Validators:    []validator.String{specPathValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"content": schema.StringAttribute{
				Required:    true,
				Description: "TOML content of the spec file.",
			},
			"title": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("OpenTofu spec file update"),
				Description: "Title applied to ChangeSets created by this resource.",
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Description applied to ChangeSets created by this resource.",
			},
			"external_ref": schema.StringAttribute{
				Optional:    true,
				Description: "Optional external ticket or change reference (1–200 characters) attached to ChangeSets.",
				Validators:  []validator.String{stringvalidator.LengthBetween(1, 200)},
			},
			"start_rollout": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether merging a ChangeSet immediately starts rollouts for affected agent kinds (default `true`).",
			},
			"delete_on_destroy": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether destroying this resource deletes the spec file from Strataplane (default `true`).",
			},
			"staged_secret_name": schema.StringAttribute{
				Optional:    true,
				Description: "Optional Secret `metadata.name` when staging an initial value via `staged_secret_value_wo`. If omitted, automatically matches the newly added Secret in this file.",
			},
			"staged_secret_value_wo": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only initial plaintext secret value staged on the ChangeSet when creating a new `secrets/*.toml` file (never stored in state or plans). Use `strataplane_secret_version` for rotations.",
			},
			"staged_secret_value_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Optional trigger integer paired with `staged_secret_value_wo`.",
			},
			"hash": schema.StringAttribute{
				Computed:    true,
				Description: "Server-computed canonical SHA-256 hex digest of the file.",
			},
			"kind": schema.StringAttribute{
				Computed:    true,
				Description: "Spec object kind (for example `Layer`, `Route`, `Secret`, `Settings`).",
			},
			"name": schema.StringAttribute{
				Computed:    true,
				Description: "Spec object `metadata.name`.",
			},
			"owner": schema.StringAttribute{
				Computed:    true,
				Description: "Spec object `metadata.owner` team slug.",
			},
			"revision": schema.Int64Attribute{
				Computed:    true,
				Description: "Latest Strataplane spec revision observed for this file.",
			},
			"last_change_set_number": schema.Int64Attribute{
				Computed:    true,
				Description: "Numeric ChangeSet number (`CS-<n>`) of the last merge performed by this resource, or null when adopted without changes.",
			},
		},
	}
}

func (r *specFileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func stagedSecretMapForFile(cfg specFileModel) map[string]string {
	if cfg.StagedSecretValueWO.IsNull() || cfg.StagedSecretValueWO.IsUnknown() {
		return nil
	}
	key := "*"
	if !cfg.StagedSecretName.IsNull() && !cfg.StagedSecretName.IsUnknown() && cfg.StagedSecretName.ValueString() != "" {
		key = cfg.StagedSecretName.ValueString()
	}
	return map[string]string{key: cfg.StagedSecretValueWO.ValueString()}
}

func (r *specFileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg specFileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	content := plan.Content.ValueString()
	applied, err := r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
		Title:         plan.Title.ValueString(),
		Description:   plan.Description.ValueString(),
		ExternalRef:   optionalStringPtr(plan.ExternalRef),
		Changes:       []client.FileChange{{Path: plan.Path.ValueString(), Content: &content}},
		StagedSecrets: stagedSecretMapForFile(cfg),
		StartRollout:  plan.StartRollout.ValueBool(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create spec file failed", err.Error())
		return
	}

	rev, f, err := r.c.GetSpecFile(ctx, "latest", plan.Path.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Read spec file after create failed", err.Error())
		return
	}

	plan.StagedSecretValueWO = types.StringNull()
	plan.Hash = types.StringValue(f.Hash)
	plan.Kind = types.StringValue(f.Kind)
	plan.Name = types.StringValue(f.Name)
	plan.Owner = types.StringValue(f.Owner)
	plan.Revision = types.Int64Value(rev)
	if !applied.NoOp && applied.ChangeSetNumber > 0 {
		plan.Revision = types.Int64Value(applied.Revision)
		plan.LastChangeSetNumber = types.Int64Value(applied.ChangeSetNumber)
	} else {
		plan.LastChangeSetNumber = types.Int64Null()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *specFileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state specFileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rev, f, err := r.c.GetSpecFile(ctx, "latest", state.Path.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read spec file failed", err.Error())
		return
	}

	// Preserve configured TOML when server canonical hash still matches last
	// applied hash; update content on external drift or fresh import.
	if state.Hash.IsNull() || state.Hash.ValueString() != f.Hash || state.Content.IsNull() {
		if f.Content != nil {
			state.Content = types.StringValue(*f.Content)
		}
	}
	state.StagedSecretValueWO = types.StringNull()
	state.Hash = types.StringValue(f.Hash)
	state.Kind = types.StringValue(f.Kind)
	state.Name = types.StringValue(f.Name)
	state.Owner = types.StringValue(f.Owner)
	state.Revision = types.Int64Value(rev)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *specFileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, cfg specFileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var applied *client.ApplySpecResult
	if plan.Content.ValueString() != state.Content.ValueString() {
		content := plan.Content.ValueString()
		var err error
		applied, err = r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
			Title:         plan.Title.ValueString(),
			Description:   plan.Description.ValueString(),
			ExternalRef:   optionalStringPtr(plan.ExternalRef),
			Changes:       []client.FileChange{{Path: plan.Path.ValueString(), Content: &content}},
			StagedSecrets: stagedSecretMapForFile(cfg),
			StartRollout:  plan.StartRollout.ValueBool(),
		})
		if err != nil {
			resp.Diagnostics.AddError("Update spec file failed", err.Error())
			return
		}
	}

	rev, f, err := r.c.GetSpecFile(ctx, "latest", plan.Path.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Read spec file after update failed", err.Error())
		return
	}

	plan.StagedSecretValueWO = types.StringNull()
	plan.Hash = types.StringValue(f.Hash)
	plan.Kind = types.StringValue(f.Kind)
	plan.Name = types.StringValue(f.Name)
	plan.Owner = types.StringValue(f.Owner)
	plan.Revision = types.Int64Value(rev)
	if applied != nil && !applied.NoOp && applied.ChangeSetNumber > 0 {
		plan.Revision = types.Int64Value(applied.Revision)
		plan.LastChangeSetNumber = types.Int64Value(applied.ChangeSetNumber)
	} else {
		plan.LastChangeSetNumber = state.LastChangeSetNumber
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *specFileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state specFileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !state.DeleteOnDestroy.ValueBool() {
		return
	}
	_, _, err := r.c.GetSpecFile(ctx, "latest", state.Path.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Check spec file before destroy failed", err.Error())
		return
	}
	title := state.Title.ValueString()
	if title == "" {
		title = "OpenTofu destroy " + state.Path.ValueString()
	} else {
		title = "Destroy: " + title
	}
	if _, err := r.c.ApplySpecChanges(ctx, client.ApplySpecRequest{
		Title:        title,
		Description:  state.Description.ValueString(),
		ExternalRef:  optionalStringPtr(state.ExternalRef),
		Changes:      []client.FileChange{{Path: state.Path.ValueString(), Content: nil}},
		StartRollout: state.StartRollout.ValueBool(),
	}); err != nil {
		resp.Diagnostics.AddError("Destroy spec file failed", err.Error())
	}
}

func (r *specFileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	p := strings.TrimSpace(req.ID)
	if !isValidSpecPath(p) {
		resp.Diagnostics.AddError("Invalid import path", fmt.Sprintf("Expected a relative Strataplane spec path ending in .toml, got %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("path"), p)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("start_rollout"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("delete_on_destroy"), true)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("title"), "OpenTofu spec file update")...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("description"), "")...)
}
