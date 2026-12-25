package provider

import (
	"context"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

// ===========================================================================
// strataplane_enrollment_token
// ===========================================================================

var (
	_ resource.Resource                = &enrollmentTokenResource{}
	_ resource.ResourceWithImportState = &enrollmentTokenResource{}
)

type enrollmentTokenResource struct{ c *client.Client }

func newEnrollmentTokenResource() resource.Resource { return &enrollmentTokenResource{} }

type enrollmentTokenModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	AgentKind        types.String `tfsdk:"agent_kind"`
	Labels           types.Map    `tfsdk:"labels"`
	HostKind         types.String `tfsdk:"host_kind"`
	HostAvailability types.String `tfsdk:"host_availability"`
	Owner            types.String `tfsdk:"owner"`
	Mode             types.String `tfsdk:"mode"`
	RequiresApproval types.Bool   `tfsdk:"requires_approval"`
	MaxUses          types.Int64  `tfsdk:"max_uses"`
	ExpiresAt        types.String `tfsdk:"expires_at"`
	RotateTrigger    types.String `tfsdk:"rotate_trigger"`
	Prefix           types.String `tfsdk:"prefix"`
	Token            types.String `tfsdk:"token"`
	AgentURL         types.String `tfsdk:"agent_url"`
	Uses             types.Int64  `tfsdk:"uses"`
	Revoked          types.Bool   `tfsdk:"revoked"`
	CreatedAt        types.String `tfsdk:"created_at"`
}

func (r *enrollmentTokenResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_enrollment_token"
}

func (r *enrollmentTokenResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an agent enrollment token for Telegraf, Vector, Elastic Agent, Alloy, OpenTelemetry Collector, Logstash, Seriesgate, or Strataplane Agent. The plaintext `token` is returned once on creation and stored in OpenTofu state — enable OpenTofu native `encryption {}`. Revoked tokens are removed from state on refresh. Import by UUID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Enrollment token UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Descriptive enrollment token name.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"agent_kind": schema.StringAttribute{
				Required:    true,
				Description: "Agent kind (`telegraf`, `elastic-agent`, `strataplane-agent`, `vector`, `logstash`, `alloy`, `otelcol`, or `seriesgate`).",
				Validators: []validator.String{
					stringvalidator.OneOf("telegraf", "elastic-agent", "strataplane-agent", "vector", "logstash", "alloy", "otelcol", "seriesgate"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"labels": schema.MapAttribute{
				ElementType:   types.StringType,
				Optional:      true,
				Computed:      true,
				Description:   "Labels automatically applied to hosts enrolled with this token.",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace(), mapplanmodifier.UseStateForUnknown()},
			},
			"host_kind": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Host kind assigned to enrolled hosts (`server`, `client`, or `pod`).",
				Validators:    []validator.String{stringvalidator.OneOf("server", "client", "pod")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"host_availability": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Availability classification for enrolled hosts (`always_on` or `intermittent`).",
				Validators:    []validator.String{stringvalidator.OneOf("always_on", "intermittent")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"owner": schema.StringAttribute{
				Optional:      true,
				Description:   "Owning team slug for hosts enrolled with this token.",
				Validators:    []validator.String{stringvalidator.RegexMatches(slugRegex, "must be a valid team slug")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"mode": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Enrollment mode (`enroll`, `class` for Telegraf class mode, or `connector` for Vector Kubernetes connector).",
				Validators:    []validator.String{stringvalidator.OneOf("enroll", "class", "connector")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"requires_approval": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Require manual admin approval before enrolled agents receive configs.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace(), boolplanmodifier.UseStateForUnknown()},
			},
			"max_uses": schema.Int64Attribute{
				Optional:      true,
				Description:   "Optional maximum number of enrollments allowed with this token.",
				Validators:    []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"expires_at": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional RFC 3339 expiration timestamp.",
				Validators:    []validator.String{rfc3339Validator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"rotate_trigger": schema.StringAttribute{
				Optional:      true,
				Description:   "Arbitrary string; changing this value revokes and recreates the enrollment token.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"prefix": schema.StringAttribute{
				Computed:      true,
				Description:   "Non-secret token prefix.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"token": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				Description:   "One-time plaintext enrollment token. Only populated on creation.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"agent_url": schema.StringAttribute{
				Computed:      true,
				Description:   "Strataplane agent listener URL returned at token creation.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"uses": schema.Int64Attribute{
				Computed:    true,
				Description: "Number of times this token has been used.",
			},
			"revoked": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether this enrollment token has been revoked.",
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "RFC 3339 creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *enrollmentTokenResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *enrollmentTokenResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan enrollmentTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var labels map[string]string
	if !plan.Labels.IsNull() && !plan.Labels.IsUnknown() {
		labels = stringMapToGo(ctx, plan.Labels, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	created, err := r.c.CreateEnrollmentToken(ctx, client.EnrollmentTokenCreate{
		Name:             plan.Name.ValueString(),
		AgentKind:        plan.AgentKind.ValueString(),
		Labels:           labels,
		HostKind:         optionalStringPtr(plan.HostKind),
		HostAvailability: optionalStringPtr(plan.HostAvailability),
		Owner:            optionalStringPtr(plan.Owner),
		Mode:             optionalStringPtr(plan.Mode),
		RequiresApproval: optionalBoolPtr(plan.RequiresApproval),
		MaxUses:          optionalInt32Ptr(plan.MaxUses),
		ExpiresAt:        optionalStringPtr(plan.ExpiresAt),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create enrollment token failed", err.Error())
		return
	}
	applyEnrollmentTokenToModel(ctx, &plan, &created.EnrollmentToken, &resp.Diagnostics)
	plan.Token = types.StringValue(created.Token)
	plan.AgentURL = types.StringValue(created.AgentURL)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *enrollmentTokenResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state enrollmentTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := r.c.ListEnrollmentTokens(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read enrollment token failed", err.Error())
		return
	}
	for i := range items {
		if items[i].ID == state.ID.ValueString() {
			if items[i].Revoked {
				resp.State.RemoveResource(ctx)
				return
			}
			applyEnrollmentTokenToModel(ctx, &state, &items[i], &resp.Diagnostics)
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *enrollmentTokenResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_enrollment_token attributes require replacement.")
}

func (r *enrollmentTokenResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state enrollmentTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.RevokeEnrollmentToken(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Revoke enrollment token failed", err.Error())
	}
}

func (r *enrollmentTokenResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func applyEnrollmentTokenToModel(ctx context.Context, m *enrollmentTokenModel, tok *client.EnrollmentToken, diags *diag.Diagnostics) {
	m.ID = types.StringValue(tok.ID)
	m.Name = types.StringValue(tok.Name)
	m.AgentKind = types.StringValue(tok.AgentKind)
	m.Labels = goMapToStringMap(ctx, tok.Labels, diags)
	m.HostKind = types.StringValue(tok.HostKind)
	m.HostAvailability = types.StringValue(tok.HostAvailability)
	m.Owner = stringPtrToValue(tok.Owner)
	m.Mode = types.StringValue(tok.Mode)
	m.RequiresApproval = types.BoolValue(tok.RequiresApproval)
	m.MaxUses = int32PtrToInt64Value(tok.MaxUses)
	m.ExpiresAt = stringPtrToValue(tok.ExpiresAt)
	m.Prefix = types.StringValue(tok.Prefix)
	m.Uses = types.Int64Value(int64(tok.Uses))
	m.Revoked = types.BoolValue(tok.Revoked)
	m.CreatedAt = types.StringValue(tok.CreatedAt)
}

// ===========================================================================
// strataplane_trust_anchor
// ===========================================================================

var (
	_ resource.Resource                = &trustAnchorResource{}
	_ resource.ResourceWithImportState = &trustAnchorResource{}
)

type trustAnchorResource struct{ c *client.Client }

func newTrustAnchorResource() resource.Resource { return &trustAnchorResource{} }

type trustAnchorModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	CAPEM       types.String `tfsdk:"ca_pem"`
	CRLURL      types.String `tfsdk:"crl_url"`
	HostMapping types.String `tfsdk:"host_mapping"`
	Subject     types.String `tfsdk:"subject"`
	NotAfter    types.String `tfsdk:"not_after"`
}

func (r *trustAnchorResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_trust_anchor"
}

func (r *trustAnchorResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a client-certificate CA trust anchor for high-assurance mTLS agent identity. Import by UUID or name.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Trust anchor UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Unique trust anchor name.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"ca_pem": schema.StringAttribute{
				Required:      true,
				Description:   "PEM-encoded CA certificate.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"crl_url": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional HTTP(S) CRL distribution point URL.",
				Validators:    []validator.String{httpURLValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"host_mapping": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Certificate field mapped to hostname (`san-dns`, `cn`, or `san-uri-spiffe`).",
				Validators:    []validator.String{stringvalidator.OneOf("san-dns", "cn", "san-uri-spiffe")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"subject": schema.StringAttribute{
				Computed:      true,
				Description:   "Parsed certificate subject DN.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"not_after": schema.StringAttribute{
				Computed:      true,
				Description:   "Parsed certificate expiry timestamp (RFC 3339).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *trustAnchorResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *trustAnchorResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan trustAnchorModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.c.CreateTrustAnchor(ctx, client.TrustAnchorCreate{
		Name:        plan.Name.ValueString(),
		CAPEM:       plan.CAPEM.ValueString(),
		CRLURL:      optionalStringPtr(plan.CRLURL),
		HostMapping: optionalStringPtr(plan.HostMapping),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create trust anchor failed", err.Error())
		return
	}
	applyTrustAnchorToModel(&plan, created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *trustAnchorResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state trustAnchorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ta, err := r.findTrustAnchor(ctx, state.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read trust anchor failed", err.Error())
		return
	}
	applyTrustAnchorToModel(&state, ta)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *trustAnchorResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_trust_anchor attributes require replacement.")
}

func (r *trustAnchorResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state trustAnchorModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteTrustAnchor(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete trust anchor failed", err.Error())
	}
}

func (r *trustAnchorResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ta, err := r.findTrustAnchor(ctx, strings.TrimSpace(req.ID))
	if err != nil {
		resp.Diagnostics.AddError("Import trust anchor failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ta.ID)...)
}

func (r *trustAnchorResource) findTrustAnchor(ctx context.Context, idOrName string) (*client.TrustAnchor, error) {
	items, err := r.c.ListTrustAnchors(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].ID == idOrName || items[i].Name == idOrName {
			return &items[i], nil
		}
	}
	return nil, client.ErrNotFound
}

func applyTrustAnchorToModel(m *trustAnchorModel, ta *client.TrustAnchor) {
	m.ID = types.StringValue(ta.ID)
	m.Name = types.StringValue(ta.Name)
	m.CAPEM = types.StringValue(ta.CAPEM)
	m.CRLURL = stringPtrToValue(ta.CRLURL)
	m.HostMapping = types.StringValue(ta.HostMapping)
	m.Subject = types.StringValue(ta.Subject)
	m.NotAfter = types.StringValue(ta.NotAfter)
}

// ===========================================================================
// strataplane_network_zone
// ===========================================================================

var (
	_ resource.Resource                = &networkZoneResource{}
	_ resource.ResourceWithImportState = &networkZoneResource{}
)

type networkZoneResource struct{ c *client.Client }

func newNetworkZoneResource() resource.Resource { return &networkZoneResource{} }

type networkZoneModel struct {
	ID     types.String `tfsdk:"id"`
	CIDR   types.String `tfsdk:"cidr"`
	Labels types.Map    `tfsdk:"labels"`
}

func (r *networkZoneResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_zone"
}

func (r *networkZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Maps a source CIDR block to automatic `zone`-source host labels (primarily for self-hosted installations where agent source IPs reach Strataplane directly). Import by UUID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Network zone UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"cidr": schema.StringAttribute{
				Required:      true,
				Description:   "IPv4 or IPv6 CIDR block (e.g. `10.10.0.0/16`).",
				Validators:    []validator.String{cidrValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"labels": schema.MapAttribute{
				ElementType:   types.StringType,
				Required:      true,
				Description:   "Host labels assigned to agents connecting from this CIDR.",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()},
			},
		},
	}
}

func (r *networkZoneResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *networkZoneResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan networkZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	labels := stringMapToGo(ctx, plan.Labels, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.c.CreateNetworkZone(ctx, client.NetworkZoneCreate{
		CIDR:   plan.CIDR.ValueString(),
		Labels: labels,
	})
	if err != nil {
		resp.Diagnostics.AddError("Create network zone failed", err.Error())
		return
	}
	plan.ID = types.StringValue(created.ID)
	plan.CIDR = types.StringValue(created.CIDR)
	plan.Labels = goMapToStringMap(ctx, created.Labels, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *networkZoneResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state networkZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := r.c.ListNetworkZones(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read network zone failed", err.Error())
		return
	}
	for i := range items {
		if items[i].ID == state.ID.ValueString() {
			state.CIDR = types.StringValue(items[i].CIDR)
			state.Labels = goMapToStringMap(ctx, items[i].Labels, &resp.Diagnostics)
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *networkZoneResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_network_zone attributes require replacement.")
}

func (r *networkZoneResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state networkZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteNetworkZone(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete network zone failed", err.Error())
	}
}

func (r *networkZoneResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
