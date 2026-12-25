package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

// ===========================================================================
// strataplane_tenant
// ===========================================================================

type tenantDataSource struct{ c *client.Client }

func newTenantDataSource() datasource.DataSource { return &tenantDataSource{} }

type tenantDataModel struct {
	ID               types.String `tfsdk:"id"`
	Slug             types.String `tfsdk:"slug"`
	DisplayName      types.String `tfsdk:"display_name"`
	State            types.String `tfsdk:"state"`
	ExternalID       types.String `tfsdk:"external_id"`
	CreatedAt        types.String `tfsdk:"created_at"`
	AgentsLimit      types.Int64  `tfsdk:"agents_limit"`
	AgentsUsed       types.Int64  `tfsdk:"agents_used"`
	ObjectBytesLimit types.Int64  `tfsdk:"object_bytes_limit"`
	ObjectBytesUsed  types.Int64  `tfsdk:"object_bytes_used"`
}

func (d *tenantDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant"
}

func (d *tenantDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the authenticated Strataplane tenant's identity, state, limits, and current usage.",
		Attributes: map[string]schema.Attribute{
			"id":                 schema.StringAttribute{Computed: true, Description: "Tenant UUID."},
			"slug":               schema.StringAttribute{Computed: true, Description: "Tenant slug."},
			"display_name":       schema.StringAttribute{Computed: true, Description: "Tenant display name."},
			"state":              schema.StringAttribute{Computed: true, Description: "Tenant lifecycle state (`active`, `suspended`, or `deleting`)."},
			"external_id":        schema.StringAttribute{Computed: true, Description: "Billing workspace external ID (service mode)."},
			"created_at":         schema.StringAttribute{Computed: true, Description: "RFC 3339 creation timestamp."},
			"agents_limit":       schema.Int64Attribute{Computed: true, Description: "Maximum allowed agents."},
			"agents_used":        schema.Int64Attribute{Computed: true, Description: "Current enrolled agent count."},
			"object_bytes_limit": schema.Int64Attribute{Computed: true, Description: "Maximum object storage bytes."},
			"object_bytes_used":  schema.Int64Attribute{Computed: true, Description: "Current object storage bytes."},
		},
	}
}

func (d *tenantDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *tenantDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	t, err := d.c.GetTenant(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read tenant failed", err.Error())
		return
	}
	state := tenantDataModel{
		ID:               types.StringValue(t.ID),
		Slug:             types.StringValue(t.Slug),
		DisplayName:      types.StringValue(t.DisplayName),
		State:            types.StringValue(t.State),
		ExternalID:       stringPtrToValue(t.ExternalID),
		CreatedAt:        types.StringValue(t.CreatedAt),
		AgentsLimit:      int64PtrToValue(t.Limits.Agents),
		AgentsUsed:       types.Int64Value(t.Usage.Agents),
		ObjectBytesLimit: int64PtrToValue(t.Limits.ObjectBytes),
		ObjectBytesUsed:  types.Int64Value(t.Usage.ObjectBytes),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ===========================================================================
// strataplane_users
// ===========================================================================

type usersDataSource struct{ c *client.Client }

func newUsersDataSource() datasource.DataSource { return &usersDataSource{} }

type userItemModel struct {
	ID          types.String `tfsdk:"id"`
	Kind        types.String `tfsdk:"kind"`
	DisplayName types.String `tfsdk:"display_name"`
	Email       types.String `tfsdk:"email"`
	Subject     types.String `tfsdk:"subject"`
	Teams       types.List   `tfsdk:"teams"`
	Disabled    types.Bool   `tfsdk:"disabled"`
}

type usersDataModel struct {
	Query types.String    `tfsdk:"query"`
	Users []userItemModel `tfsdk:"users"`
}

func (d *usersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_users"
}

func (d *usersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists members of the authenticated Strataplane tenant, optionally filtered by `query`.",
		Attributes: map[string]schema.Attribute{
			"query": schema.StringAttribute{
				Optional:    true,
				Description: "Optional search string matching display name, email, or subject.",
			},
			"users": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Matching tenant members.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":           schema.StringAttribute{Computed: true, Description: "User UUID."},
						"kind":         schema.StringAttribute{Computed: true, Description: "Principal kind (`human` or `service`)."},
						"display_name": schema.StringAttribute{Computed: true, Description: "Display name."},
						"email":        schema.StringAttribute{Computed: true, Description: "Email address, if any."},
						"subject":      schema.StringAttribute{Computed: true, Description: "OIDC or local subject."},
						"teams":        schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "Team slugs the user belongs to."},
						"disabled":     schema.BoolAttribute{Computed: true, Description: "Whether the membership is disabled in this tenant."},
					},
				},
			},
		},
	}
}

func (d *usersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *usersDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg usersDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	q := ""
	if !cfg.Query.IsNull() && !cfg.Query.IsUnknown() {
		q = cfg.Query.ValueString()
	}
	items, err := d.c.ListUsers(ctx, q)
	if err != nil {
		resp.Diagnostics.AddError("List users failed", err.Error())
		return
	}
	out := make([]userItemModel, 0, len(items))
	for _, u := range items {
		out = append(out, userItemModel{
			ID:          types.StringValue(u.ID),
			Kind:        types.StringValue(u.Kind),
			DisplayName: types.StringValue(u.DisplayName),
			Email:       stringPtrToValue(u.Email),
			Subject:     types.StringValue(u.Subject),
			Teams:       sliceToStringList(ctx, u.Teams, &resp.Diagnostics),
			Disabled:    types.BoolValue(u.Disabled),
		})
	}
	cfg.Users = out
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}

// ===========================================================================
// strataplane_hosts
// ===========================================================================

type hostsDataSource struct{ c *client.Client }

func newHostsDataSource() datasource.DataSource { return &hostsDataSource{} }

type hostItemModel struct {
	ID           types.String `tfsdk:"id"`
	Name         types.String `tfsdk:"name"`
	Kind         types.String `tfsdk:"kind"`
	Availability types.String `tfsdk:"availability"`
	Owner        types.String `tfsdk:"owner"`
	Labels       types.Map    `tfsdk:"labels"`
	LastSeenAt   types.String `tfsdk:"last_seen_at"`
}

type hostsDataModel struct {
	Selector     types.String    `tfsdk:"selector"`
	Kind         types.String    `tfsdk:"kind"`
	Owner        types.String    `tfsdk:"owner"`
	Availability types.String    `tfsdk:"availability"`
	Hosts        []hostItemModel `tfsdk:"hosts"`
}

func (d *hostsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_hosts"
}

func (d *hostsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists hosts in the Strataplane tenant with optional label selector, kind, owner, and availability filters.",
		Attributes: map[string]schema.Attribute{
			"selector":     schema.StringAttribute{Optional: true, Description: "Optional short-form label selector (e.g. `os=linux,device_role=workstation`)."},
			"kind":         schema.StringAttribute{Optional: true, Description: "Optional host kind filter (`server`, `client`, or `pod`)."},
			"owner":        schema.StringAttribute{Optional: true, Description: "Optional owning team slug filter."},
			"availability": schema.StringAttribute{Optional: true, Description: "Optional availability filter (`always_on` or `intermittent`)."},
			"hosts": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Matching hosts.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":           schema.StringAttribute{Computed: true, Description: "Host UUID."},
						"name":         schema.StringAttribute{Computed: true, Description: "Host name."},
						"kind":         schema.StringAttribute{Computed: true, Description: "Host kind (`server`, `client`, or `pod`)."},
						"availability": schema.StringAttribute{Computed: true, Description: "Host availability (`always_on` or `intermittent`)."},
						"owner":        schema.StringAttribute{Computed: true, Description: "Owning team slug, if assigned."},
						"labels":       schema.MapAttribute{Computed: true, ElementType: types.StringType, Description: "Effective host labels."},
						"last_seen_at": schema.StringAttribute{Computed: true, Description: "RFC 3339 timestamp when any agent on the host was last seen."},
					},
				},
			},
		},
	}
}

func (d *hostsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *hostsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg hostsDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.c.ListHosts(ctx, client.HostFilter{
		Selector:     cfg.Selector.ValueString(),
		Kind:         cfg.Kind.ValueString(),
		Owner:        cfg.Owner.ValueString(),
		Availability: cfg.Availability.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("List hosts failed", err.Error())
		return
	}
	out := make([]hostItemModel, 0, len(items))
	for _, h := range items {
		out = append(out, hostItemModel{
			ID:           types.StringValue(h.ID),
			Name:         types.StringValue(h.Name),
			Kind:         types.StringValue(h.Kind),
			Availability: types.StringValue(h.Availability),
			Owner:        stringPtrToValue(h.Owner),
			Labels:       goMapToStringMap(ctx, h.Labels, &resp.Diagnostics),
			LastSeenAt:   stringPtrToValue(h.LastSeenAt),
		})
	}
	cfg.Hosts = out
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}

// ===========================================================================
// strataplane_agents
// ===========================================================================

type agentsDataSource struct{ c *client.Client }

func newAgentsDataSource() datasource.DataSource { return &agentsDataSource{} }

type agentItemModel struct {
	ID              types.String `tfsdk:"id"`
	HostID          types.String `tfsdk:"host_id"`
	HostName        types.String `tfsdk:"host_name"`
	Kind            types.String `tfsdk:"kind"`
	Version         types.String `tfsdk:"version"`
	Health          types.String `tfsdk:"health"`
	Sync            types.String `tfsdk:"sync"`
	PendingApproval types.Bool   `tfsdk:"pending_approval"`
	Quarantined     types.Bool   `tfsdk:"quarantined"`
	EnrolledAt      types.String `tfsdk:"enrolled_at"`
	LastSeenAt      types.String `tfsdk:"last_seen_at"`
}

type agentsDataModel struct {
	Selector types.String     `tfsdk:"selector"`
	Kind     types.String     `tfsdk:"kind"`
	Health   types.String     `tfsdk:"health"`
	Sync     types.String     `tfsdk:"sync"`
	Agents   []agentItemModel `tfsdk:"agents"`
}

func (d *agentsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents"
}

func (d *agentsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists enrolled agent instances in the Strataplane tenant with optional filters.",
		Attributes: map[string]schema.Attribute{
			"selector": schema.StringAttribute{Optional: true, Description: "Optional short-form host label selector."},
			"kind":     schema.StringAttribute{Optional: true, Description: "Optional agent kind filter (`telegraf`, `vector`, etc.)."},
			"health":   schema.StringAttribute{Optional: true, Description: "Optional health filter (`ok`, `degraded`, `failed`, etc.)."},
			"sync":     schema.StringAttribute{Optional: true, Description: "Optional sync filter (`in_sync`, `out_of_sync`, etc.)."},
			"agents": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Matching enrolled agents.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":               schema.StringAttribute{Computed: true, Description: "Agent instance UUID."},
						"host_id":          schema.StringAttribute{Computed: true, Description: "Host UUID."},
						"host_name":        schema.StringAttribute{Computed: true, Description: "Host name."},
						"kind":             schema.StringAttribute{Computed: true, Description: "Agent kind."},
						"version":          schema.StringAttribute{Computed: true, Description: "Reported agent version."},
						"health":           schema.StringAttribute{Computed: true, Description: "Current health state."},
						"sync":             schema.StringAttribute{Computed: true, Description: "Current config sync state."},
						"pending_approval": schema.BoolAttribute{Computed: true, Description: "Whether the enrollment awaits admin approval."},
						"quarantined":      schema.BoolAttribute{Computed: true, Description: "Whether the agent is quarantined."},
						"enrolled_at":      schema.StringAttribute{Computed: true, Description: "RFC 3339 enrollment timestamp."},
						"last_seen_at":     schema.StringAttribute{Computed: true, Description: "RFC 3339 last check-in timestamp."},
					},
				},
			},
		},
	}
}

func (d *agentsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (d *agentsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg agentsDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.c.ListAgents(ctx, client.AgentFilter{
		Selector: cfg.Selector.ValueString(),
		Kind:     cfg.Kind.ValueString(),
		Health:   cfg.Health.ValueString(),
		Sync:     cfg.Sync.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("List agents failed", err.Error())
		return
	}
	out := make([]agentItemModel, 0, len(items))
	for _, a := range items {
		out = append(out, agentItemModel{
			ID:              types.StringValue(a.ID),
			HostID:          types.StringValue(a.HostID),
			HostName:        types.StringValue(a.HostName),
			Kind:            types.StringValue(a.Kind),
			Version:         stringPtrToValue(a.Version),
			Health:          types.StringValue(a.Health),
			Sync:            types.StringValue(a.Sync),
			PendingApproval: types.BoolValue(a.PendingApproval),
			Quarantined:     types.BoolValue(a.Quarantined),
			EnrolledAt:      types.StringValue(a.EnrolledAt),
			LastSeenAt:      stringPtrToValue(a.LastSeenAt),
		})
	}
	cfg.Agents = out
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
