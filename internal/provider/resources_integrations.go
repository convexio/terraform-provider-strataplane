package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

// ===========================================================================
// strataplane_connection
// ===========================================================================

var (
	_ resource.Resource                = &connectionResource{}
	_ resource.ResourceWithImportState = &connectionResource{}
)

type connectionResource struct{ c *client.Client }

func newConnectionResource() resource.Resource { return &connectionResource{} }

type connectionModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	Kind                types.String `tfsdk:"kind"`
	ConfigJSON          types.String `tfsdk:"config_json"`
	CredentialWO        types.String `tfsdk:"credential_wo"`
	CredentialWOVersion types.Int64  `tfsdk:"credential_wo_version"`
	LabelKeys           types.List   `tfsdk:"label_keys"`
	LimitsJSON          types.String `tfsdk:"limits_json"`
	Enabled             types.Bool   `tfsdk:"enabled"`
	CredentialSet       types.Bool   `tfsdk:"credential_set"`
	CreatedAt           types.String `tfsdk:"created_at"`
	UpdatedAt           types.String `tfsdk:"updated_at"`
}

func (r *connectionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_connection"
}

func (r *connectionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an external tenant connection (`inventory`, `directory`, `vault`, `cyberark`, `git`, `grafana-cloud`, `infoblox`, `grafana`, `prometheus`, `elasticsearch`, or `catalog`). Connection credentials use write-only attributes and never enter OpenTofu state. Import by UUID or name.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Connection UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Unique connection name (lowercase letters, digits, and dashes).",
				Validators:    []validator.String{stringvalidator.RegexMatches(slugRegex, "must be a lowercase slug")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"kind": schema.StringAttribute{
				Required:    true,
				Description: "Connection kind (`inventory`, `directory`, `vault`, `cyberark`, `git`, `grafana-cloud`, `infoblox`, `grafana`, `prometheus`, `elasticsearch`, or `catalog`).",
				Validators: []validator.String{
					stringvalidator.OneOf("inventory", "directory", "vault", "cyberark", "git", "grafana-cloud", "infoblox", "grafana", "prometheus", "elasticsearch", "catalog"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"config_json": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Kind-specific non-secret configuration encoded as a JSON object.",
				Validators:    []validator.String{jsonObjectValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"credential_wo": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only connection credential stored encrypted on Strataplane and never written to OpenTofu state. Pair with `credential_wo_version` to rotate or clear.",
			},
			"credential_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Increment to apply an updated `credential_wo` (or clear the stored credential when `credential_wo` is null).",
			},
			"label_keys": schema.ListAttribute{
				ElementType:   types.StringType,
				Optional:      true,
				Computed:      true,
				Description:   "Label keys owned by an `inventory` connection.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"limits_json": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Optional guard-rail limits encoded as a JSON object (`agents_changed_percent`, `agents_changed_min`, `hosts_losing_labels`, `members_removed`).",
				Validators:    []validator.String{jsonObjectValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether the connection is enabled.",
			},
			"credential_set": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether Strataplane currently stores a credential for this connection.",
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "RFC 3339 creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Computed:    true,
				Description: "RFC 3339 last-update timestamp.",
			},
		},
	}
}

func (r *connectionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *connectionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg connectionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	createReq := client.ConnectionCreate{
		Name:       plan.Name.ValueString(),
		Kind:       plan.Kind.ValueString(),
		Credential: optionalStringPtr(cfg.CredentialWO),
	}
	if !plan.ConfigJSON.IsNull() && !plan.ConfigJSON.IsUnknown() {
		createReq.Config = json.RawMessage(plan.ConfigJSON.ValueString())
	}
	if !plan.LabelKeys.IsNull() && !plan.LabelKeys.IsUnknown() {
		createReq.LabelKeys = stringListToSlice(ctx, plan.LabelKeys, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if !plan.LimitsJSON.IsNull() && !plan.LimitsJSON.IsUnknown() {
		createReq.Limits = json.RawMessage(plan.LimitsJSON.ValueString())
	}
	created, err := r.c.CreateConnection(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError("Create connection failed", err.Error())
		return
	}
	// ConnectionCreate always creates enabled=true; apply enabled=false immediately if requested.
	if !plan.Enabled.IsNull() && !plan.Enabled.IsUnknown() && !plan.Enabled.ValueBool() && created.Enabled {
		updated, uerr := r.c.UpdateConnection(ctx, created.ID, map[string]any{"enabled": false})
		if uerr != nil {
			resp.Diagnostics.AddError("Disable connection after create failed", uerr.Error())
			return
		}
		created = updated
	}
	applyConnectionToModel(ctx, &plan, created, &resp.Diagnostics)
	plan.CredentialWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *connectionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state connectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	conn, err := r.findConnection(ctx, state.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read connection failed", err.Error())
		return
	}
	applyConnectionToModel(ctx, &state, conn, &resp.Diagnostics)
	state.CredentialWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *connectionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan, cfg connectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	patch := map[string]any{}
	if !plan.ConfigJSON.IsNull() && !plan.ConfigJSON.IsUnknown() {
		patch["config"] = json.RawMessage(plan.ConfigJSON.ValueString())
	}
	if !plan.LabelKeys.IsNull() && !plan.LabelKeys.IsUnknown() {
		keys := stringListToSlice(ctx, plan.LabelKeys, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		patch["label_keys"] = keys
	}
	if !plan.LimitsJSON.IsNull() && !plan.LimitsJSON.IsUnknown() {
		patch["limits"] = json.RawMessage(plan.LimitsJSON.ValueString())
	}
	if !plan.Enabled.IsNull() && !plan.Enabled.IsUnknown() {
		patch["enabled"] = plan.Enabled.ValueBool()
	}
	if !plan.CredentialWOVersion.Equal(state.CredentialWOVersion) {
		if !cfg.CredentialWO.IsNull() && !cfg.CredentialWO.IsUnknown() && cfg.CredentialWO.ValueString() != "" {
			patch["credential"] = cfg.CredentialWO.ValueString()
		} else {
			patch["credential"] = nil
		}
	}
	updated, err := r.c.UpdateConnection(ctx, state.ID.ValueString(), patch)
	if err != nil {
		resp.Diagnostics.AddError("Update connection failed", err.Error())
		return
	}
	applyConnectionToModel(ctx, &plan, updated, &resp.Diagnostics)
	plan.CredentialWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *connectionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state connectionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteConnection(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete connection failed", err.Error())
	}
}

func (r *connectionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	conn, err := r.findConnection(ctx, strings.TrimSpace(req.ID))
	if err != nil {
		resp.Diagnostics.AddError("Import connection failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), conn.ID)...)
}

func (r *connectionResource) findConnection(ctx context.Context, idOrName string) (*client.Connection, error) {
	if uuidRegex.MatchString(idOrName) {
		return r.c.GetConnection(ctx, idOrName)
	}
	items, err := r.c.ListConnections(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Name == idOrName {
			return &items[i], nil
		}
	}
	return nil, client.ErrNotFound
}

func applyConnectionToModel(ctx context.Context, m *connectionModel, c *client.Connection, diags *diag.Diagnostics) {
	m.ID = types.StringValue(c.ID)
	m.Name = types.StringValue(c.Name)
	m.Kind = types.StringValue(c.Kind)
	m.ConfigJSON = preserveJSONIfEqual(m.ConfigJSON, c.Config)
	m.LabelKeys = sliceToStringList(ctx, c.LabelKeys, diags)
	m.LimitsJSON = preserveJSONIfEqual(m.LimitsJSON, c.Limits)
	m.Enabled = types.BoolValue(c.Enabled)
	m.CredentialSet = types.BoolValue(c.CredentialSet)
	m.CreatedAt = types.StringValue(c.CreatedAt)
	m.UpdatedAt = types.StringValue(c.UpdatedAt)
}

// ===========================================================================
// strataplane_audit_sink
// ===========================================================================

var (
	_ resource.Resource                = &auditSinkResource{}
	_ resource.ResourceWithImportState = &auditSinkResource{}
)

type auditSinkResource struct{ c *client.Client }

func newAuditSinkResource() resource.Resource { return &auditSinkResource{} }

type auditSinkModel struct {
	ID                  types.String `tfsdk:"id"`
	Kind                types.String `tfsdk:"kind"`
	ConfigJSON          types.String `tfsdk:"config_json"`
	CredentialWO        types.String `tfsdk:"credential_wo"`
	CredentialWOVersion types.Int64  `tfsdk:"credential_wo_version"`
	StartAfterSeq       types.Int64  `tfsdk:"start_after_seq"`
	CredentialSet       types.Bool   `tfsdk:"credential_set"`
	CursorSeq           types.Int64  `tfsdk:"cursor_seq"`
	CreatedAt           types.String `tfsdk:"created_at"`
}

func (r *auditSinkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_audit_sink"
}

func (r *auditSinkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an audit log export sink (`syslog` or `webhook`). Webhook authorization headers use write-only attributes and never enter OpenTofu state. Import by UUID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Audit sink UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"kind": schema.StringAttribute{
				Required:      true,
				Description:   "Sink kind (`syslog` or `webhook`).",
				Validators:    []validator.String{stringvalidator.OneOf("syslog", "webhook")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"config_json": schema.StringAttribute{
				Required:    true,
				Description: "Sink target configuration encoded as a JSON object (`{\"url\":\"https://...\"}` for `webhook`, or `{\"address\":\"host:port\",\"tls\":true}` for `syslog`).",
				Validators:  []validator.String{jsonObjectValidator{}},
			},
			"credential_wo": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only `Authorization` header value for `webhook` sinks; never stored in OpenTofu state.",
			},
			"credential_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Increment to apply an updated `credential_wo` (or clear it when `credential_wo` is null).",
			},
			"start_after_seq": schema.Int64Attribute{
				Optional:      true,
				Description:   "Optional audit sequence number to start exporting after (defaults to current chain end).",
				Validators:    []validator.Int64{int64validator.AtLeast(0)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"credential_set": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether Strataplane currently stores a credential for this sink.",
			},
			"cursor_seq": schema.Int64Attribute{
				Computed:    true,
				Description: "Last exported audit sequence number.",
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "RFC 3339 creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *auditSinkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *auditSinkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg auditSinkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.c.CreateAuditSink(ctx, client.AuditSinkCreate{
		Kind:          plan.Kind.ValueString(),
		Config:        json.RawMessage(plan.ConfigJSON.ValueString()),
		Credential:    optionalStringPtr(cfg.CredentialWO),
		StartAfterSeq: optionalInt64Ptr(plan.StartAfterSeq),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create audit sink failed", err.Error())
		return
	}
	applyAuditSinkToModel(&plan, created)
	plan.CredentialWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *auditSinkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state auditSinkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := r.c.ListAuditSinks(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read audit sink failed", err.Error())
		return
	}
	for i := range items {
		if items[i].ID == state.ID.ValueString() {
			applyAuditSinkToModel(&state, &items[i])
			state.CredentialWO = types.StringNull()
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *auditSinkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan, cfg auditSinkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	patch := map[string]any{
		"config": json.RawMessage(plan.ConfigJSON.ValueString()),
	}
	if !plan.CredentialWOVersion.Equal(state.CredentialWOVersion) {
		if !cfg.CredentialWO.IsNull() && !cfg.CredentialWO.IsUnknown() && cfg.CredentialWO.ValueString() != "" {
			patch["credential"] = cfg.CredentialWO.ValueString()
		} else {
			patch["credential"] = nil
		}
	}
	updated, err := r.c.UpdateAuditSink(ctx, state.ID.ValueString(), patch, "")
	if err != nil {
		resp.Diagnostics.AddError("Update audit sink failed", err.Error())
		return
	}
	applyAuditSinkToModel(&plan, updated)
	plan.CredentialWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *auditSinkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state auditSinkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteAuditSink(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete audit sink failed", err.Error())
	}
}

func (r *auditSinkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func applyAuditSinkToModel(m *auditSinkModel, s *client.AuditSink) {
	m.ID = types.StringValue(s.ID)
	m.Kind = types.StringValue(s.Kind)
	m.ConfigJSON = preserveJSONIfEqual(m.ConfigJSON, s.Config)
	m.CredentialSet = types.BoolValue(s.CredentialSet)
	m.CursorSeq = types.Int64Value(s.CursorSeq)
	m.CreatedAt = types.StringValue(s.CreatedAt)
}

// ===========================================================================
// strataplane_assistant_providers
// ===========================================================================

var (
	_ resource.Resource                = &assistantProvidersResource{}
	_ resource.ResourceWithImportState = &assistantProvidersResource{}
)

type assistantProvidersResource struct{ c *client.Client }

func newAssistantProvidersResource() resource.Resource { return &assistantProvidersResource{} }

type assistantProvidersModel struct {
	ID               types.String `tfsdk:"id"`
	ProvidersJSON    types.String `tfsdk:"providers_json"`
	APIKeysWO        types.Map    `tfsdk:"api_keys_wo"`
	APIKeysWOVersion types.Int64  `tfsdk:"api_keys_wo_version"`
}

type assistantProviderNormalized struct {
	Name    string          `json:"name"`
	Kind    string          `json:"kind"`
	BaseURL string          `json:"base_url"`
	Models  json.RawMessage `json:"models"`
	Enabled bool            `json:"enabled"`
}

func (r *assistantProvidersResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_assistant_providers"
}

func (r *assistantProvidersResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the tenant's assistant LLM provider list (`PUT /api/v1/assistant/providers`). Platform-managed providers are ignored so they do not conflict. API keys are write-only and never stored in OpenTofu state. Destroying resets tenant-configured providers to an empty list. Import with ID `assistant_providers`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Singleton identifier (`assistant_providers`).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"providers_json": schema.StringAttribute{
				Required:    true,
				Description: "JSON array of provider definitions (`name`, `kind`, `base_url`, `models`, `enabled`). Do not include `api_key` here; supply keys via `api_keys_wo`.",
				Validators:  []validator.String{jsonArrayValidator{}},
			},
			"api_keys_wo": schema.MapAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only map of provider `name` to API key. Omitted keys preserve the server-stored key during updates.",
			},
			"api_keys_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Increment to apply updated keys from `api_keys_wo`.",
			},
		},
	}
}

func (r *assistantProvidersResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *assistantProvidersResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg assistantProvidersModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, etag, err := r.c.ListAssistantProviders(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read assistant providers before create failed", err.Error())
		return
	}
	apiKeys := stringMapToGo(ctx, cfg.APIKeysWO, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	writes, err := buildAssistantProviderWrites(plan.ProvidersJSON.ValueString(), apiKeys, true)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("providers_json"), "Invalid providers_json", err.Error())
		return
	}
	items, _, err := r.c.ReplaceAssistantProviders(ctx, writes, etag)
	if err != nil {
		resp.Diagnostics.AddError("Replace assistant providers failed", err.Error())
		return
	}
	plan.ID = types.StringValue("assistant_providers")
	plan.ProvidersJSON = preserveAssistantProvidersJSON(plan.ProvidersJSON, items)
	plan.APIKeysWO = types.MapNull(types.StringType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *assistantProvidersResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state assistantProvidersModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, _, err := r.c.ListAssistantProviders(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read assistant providers failed", err.Error())
		return
	}
	state.ID = types.StringValue("assistant_providers")
	state.ProvidersJSON = preserveAssistantProvidersJSON(state.ProvidersJSON, items)
	state.APIKeysWO = types.MapNull(types.StringType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *assistantProvidersResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan, cfg assistantProvidersModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, etag, err := r.c.ListAssistantProviders(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read assistant providers before update failed", err.Error())
		return
	}
	sendKeys := !plan.APIKeysWOVersion.Equal(state.APIKeysWOVersion)
	var apiKeys map[string]string
	if sendKeys {
		apiKeys = stringMapToGo(ctx, cfg.APIKeysWO, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	writes, err := buildAssistantProviderWrites(plan.ProvidersJSON.ValueString(), apiKeys, sendKeys)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("providers_json"), "Invalid providers_json", err.Error())
		return
	}
	items, _, err := r.c.ReplaceAssistantProviders(ctx, writes, etag)
	if err != nil {
		resp.Diagnostics.AddError("Update assistant providers failed", err.Error())
		return
	}
	plan.ID = types.StringValue("assistant_providers")
	plan.ProvidersJSON = preserveAssistantProvidersJSON(plan.ProvidersJSON, items)
	plan.APIKeysWO = types.MapNull(types.StringType)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *assistantProvidersResource) Delete(ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	_, etag, err := r.c.ListAssistantProviders(ctx)
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Read assistant providers before delete failed", err.Error())
		return
	}
	if _, _, err := r.c.ReplaceAssistantProviders(ctx, []client.LLMProviderWrite{}, etag); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Clear assistant providers failed", err.Error())
	}
}

func (r *assistantProvidersResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = "assistant_providers"
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

func buildAssistantProviderWrites(raw string, apiKeys map[string]string, sendKeys bool) ([]client.LLMProviderWrite, error) {
	var writes []client.LLMProviderWrite
	if err := json.Unmarshal([]byte(raw), &writes); err != nil {
		return nil, err
	}
	for i := range writes {
		writes[i].APIKey = nil
		if sendKeys {
			if key, ok := apiKeys[writes[i].Name]; ok && key != "" {
				k := key
				writes[i].APIKey = &k
			}
		}
	}
	return writes, nil
}

func preserveAssistantProvidersJSON(prior types.String, items []client.LLMProvider) types.String {
	tenantOnly := make([]assistantProviderNormalized, 0, len(items))
	for _, p := range items {
		if p.Managed {
			continue
		}
		models := p.Models
		if len(models) == 0 {
			models = json.RawMessage("[]")
		}
		tenantOnly = append(tenantOnly, assistantProviderNormalized{
			Name:    p.Name,
			Kind:    p.Kind,
			BaseURL: p.BaseURL,
			Models:  models,
			Enabled: p.Enabled,
		})
	}
	raw, err := json.Marshal(tenantOnly)
	if err != nil {
		return types.StringValue("[]")
	}
	return preserveJSONIfEqual(prior, raw)
}

// ===========================================================================
// strataplane_secret_version
// ===========================================================================

var (
	_ resource.Resource                = &secretVersionResource{}
	_ resource.ResourceWithImportState = &secretVersionResource{}
)

type secretVersionResource struct{ c *client.Client }

func newSecretVersionResource() resource.Resource { return &secretVersionResource{} }

type secretVersionModel struct {
	ID               types.String `tfsdk:"id"`
	SecretName       types.String `tfsdk:"secret_name"`
	ValueWO          types.String `tfsdk:"value_wo"`
	ValueWOVersion   types.Int64  `tfsdk:"value_wo_version"`
	Comment          types.String `tfsdk:"comment"`
	DisableOnDestroy types.Bool   `tfsdk:"disable_on_destroy"`
	CurrentVersion   types.Int64  `tfsdk:"current_version"`
	Owner            types.String `tfsdk:"owner"`
}

func (r *secretVersionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret_version"
}

func (r *secretVersionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Pushes write-only encrypted values into an existing Strataplane `Secret` (whose metadata and grants are declared in `spec/secrets/<name>.toml`). Plaintext values never enter OpenTofu state. Increment `value_wo_version` to rotate. By default destroying removes the resource from state without disabling the live version unless `disable_on_destroy = true`. Import by `<secret_name>`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Secret name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"secret_name": schema.StringAttribute{
				Required:      true,
				Description:   "Name of the Strataplane Secret (`^[A-Za-z0-9_]+$`).",
				Validators:    []validator.String{stringvalidator.RegexMatches(secretNameRegex, "must match ^[A-Za-z0-9_]+$")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"value_wo": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				WriteOnly:   true,
				Description: "Write-only secret plaintext pushed to Strataplane; never stored in OpenTofu state. Required on create and whenever `value_wo_version` increments.",
			},
			"value_wo_version": schema.Int64Attribute{
				Required:    true,
				Description: "Monotonic version trigger. Incrementing this value pushes a new secret version from `value_wo`.",
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"comment": schema.StringAttribute{
				Optional:    true,
				Description: "Optional audit comment recorded with each pushed secret version.",
			},
			"disable_on_destroy": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "If `true`, destroying this resource disables the tracked `current_version` on Strataplane. Defaults to `false` (forget-only) so removing state does not disrupt running agents.",
			},
			"current_version": schema.Int64Attribute{
				Computed:    true,
				Description: "Latest active version number reported by Strataplane.",
			},
			"owner": schema.StringAttribute{
				Computed:    true,
				Description: "Owning team slug from the Secret's spec metadata.",
			},
		},
	}
}

func (r *secretVersionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *secretVersionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, cfg secretVersionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.ValueWO.IsNull() || cfg.ValueWO.IsUnknown() || cfg.ValueWO.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("value_wo"),
			"Missing write-only secret value",
			"Creating strataplane_secret_version requires a non-empty `value_wo` (or import an existing secret instead).",
		)
		return
	}
	name := plan.SecretName.ValueString()
	ver, err := r.c.WriteSecretValue(ctx, name, client.WriteSecretValueRequest{
		Value:   cfg.ValueWO.ValueString(),
		Comment: optionalStringPtr(plan.Comment),
	})
	if err != nil {
		resp.Diagnostics.AddError("Write secret version failed", err.Error())
		return
	}
	sec, err := r.c.GetSecret(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Read secret after write failed", err.Error())
		return
	}
	plan.ID = types.StringValue(name)
	plan.CurrentVersion = types.Int64Value(int64(ver.Version))
	plan.Owner = types.StringValue(sec.Owner)
	plan.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *secretVersionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state secretVersionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.ID.ValueString()
	if name == "" {
		name = state.SecretName.ValueString()
	}
	sec, err := r.c.GetSecret(ctx, name)
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read secret failed", err.Error())
		return
	}
	state.ID = types.StringValue(sec.Name)
	state.SecretName = types.StringValue(sec.Name)
	state.Owner = types.StringValue(sec.Owner)
	state.CurrentVersion = int32PtrToInt64Value(sec.CurrentVersion)
	state.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *secretVersionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan, cfg secretVersionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := state.SecretName.ValueString()
	if !plan.ValueWOVersion.Equal(state.ValueWOVersion) {
		if cfg.ValueWO.IsNull() || cfg.ValueWO.IsUnknown() || cfg.ValueWO.ValueString() == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("value_wo"),
				"Missing write-only secret value",
				"Incrementing `value_wo_version` requires a non-empty `value_wo`.",
			)
			return
		}
		ver, err := r.c.WriteSecretValue(ctx, name, client.WriteSecretValueRequest{
			Value:   cfg.ValueWO.ValueString(),
			Comment: optionalStringPtr(plan.Comment),
		})
		if err != nil {
			resp.Diagnostics.AddError("Rotate secret version failed", err.Error())
			return
		}
		plan.CurrentVersion = types.Int64Value(int64(ver.Version))
	} else {
		plan.CurrentVersion = state.CurrentVersion
	}
	sec, err := r.c.GetSecret(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Read secret after update failed", err.Error())
		return
	}
	plan.ID = types.StringValue(name)
	plan.Owner = types.StringValue(sec.Owner)
	if sec.CurrentVersion != nil {
		plan.CurrentVersion = types.Int64Value(int64(*sec.CurrentVersion))
	}
	plan.ValueWO = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *secretVersionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state secretVersionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !state.DisableOnDestroy.ValueBool() || state.CurrentVersion.IsNull() || state.CurrentVersion.IsUnknown() {
		return
	}
	if err := r.c.DisableSecretVersion(ctx, state.SecretName.ValueString(), int32(state.CurrentVersion.ValueInt64())); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Disable secret version failed", err.Error())
	}
}

func (r *secretVersionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	name := strings.TrimSpace(req.ID)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("secret_name"), name)...)
}
