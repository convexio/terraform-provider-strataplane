package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

// ===========================================================================
// strataplane_team
// ===========================================================================

var (
	_ resource.Resource                = &teamResource{}
	_ resource.ResourceWithImportState = &teamResource{}
)

type teamResource struct{ c *client.Client }

func newTeamResource() resource.Resource { return &teamResource{} }

type teamModel struct {
	ID          types.String `tfsdk:"id"`
	Slug        types.String `tfsdk:"slug"`
	DisplayName types.String `tfsdk:"display_name"`
	Source      types.String `tfsdk:"source"`
	ExternalID  types.String `tfsdk:"external_id"`
}

func (r *teamResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team"
}

func (r *teamResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Strataplane tenant team (`local` or `oidc`). Import by team UUID or slug.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Team UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"slug": schema.StringAttribute{
				Required:    true,
				Description: "Stable lowercase team slug used as `metadata.owner` in Strataplane specs.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(slugRegex, "must be a lowercase DNS-style slug"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"display_name": schema.StringAttribute{
				Required:    true,
				Description: "Human-readable team display name.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"source": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("local"),
				Description: "Team membership source (`local` or `oidc`; default `local`).",
				Validators:  []validator.String{stringvalidator.OneOf("local", "oidc")},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"external_id": schema.StringAttribute{
				Optional:    true,
				Description: "Optional external group identifier for OIDC-synced teams.",
			},
		},
	}
}

func (r *teamResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *teamResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan teamModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	src := plan.Source.ValueString()
	created, err := r.c.CreateTeam(ctx, client.TeamCreate{
		Slug:        plan.Slug.ValueString(),
		DisplayName: plan.DisplayName.ValueString(),
		Source:      &src,
		ExternalID:  optionalStringPtr(plan.ExternalID),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create team failed", err.Error())
		return
	}
	plan.ID = types.StringValue(created.ID)
	plan.Slug = types.StringValue(created.Slug)
	plan.DisplayName = types.StringValue(created.DisplayName)
	plan.Source = types.StringValue(created.Source)
	plan.ExternalID = stringPtrToValue(created.ExternalID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *teamResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state teamModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	team, err := r.findTeam(ctx, state.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read team failed", err.Error())
		return
	}
	state.ID = types.StringValue(team.ID)
	state.Slug = types.StringValue(team.Slug)
	state.DisplayName = types.StringValue(team.DisplayName)
	state.Source = types.StringValue(team.Source)
	state.ExternalID = stringPtrToValue(team.ExternalID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *teamResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan teamModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, etag, err := r.c.GetTeam(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Read team before update failed", err.Error())
		return
	}
	dn := plan.DisplayName.ValueString()
	updated, err := r.c.UpdateTeam(ctx, state.ID.ValueString(), client.TeamUpdate{
		DisplayName: &dn,
		ExternalID:  optionalStringPtr(plan.ExternalID),
	}, etag)
	if err != nil {
		resp.Diagnostics.AddError("Update team failed", err.Error())
		return
	}
	plan.ID = types.StringValue(updated.ID)
	plan.Slug = types.StringValue(updated.Slug)
	plan.DisplayName = types.StringValue(updated.DisplayName)
	plan.Source = types.StringValue(updated.Source)
	plan.ExternalID = stringPtrToValue(updated.ExternalID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *teamResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state teamModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteTeam(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete team failed", err.Error())
	}
}

func (r *teamResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	team, err := r.findTeam(ctx, strings.TrimSpace(req.ID))
	if err != nil {
		resp.Diagnostics.AddError("Import team failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), team.ID)...)
}

func (r *teamResource) findTeam(ctx context.Context, idOrSlug string) (*client.Team, error) {
	if uuidRegex.MatchString(idOrSlug) {
		team, _, err := r.c.GetTeam(ctx, idOrSlug)
		return team, err
	}
	teams, err := r.c.ListTeams(ctx)
	if err != nil {
		return nil, err
	}
	for i := range teams {
		if teams[i].Slug == idOrSlug {
			return &teams[i], nil
		}
	}
	return nil, client.ErrNotFound
}

// ===========================================================================
// strataplane_team_member
// ===========================================================================

var (
	_ resource.Resource                = &teamMemberResource{}
	_ resource.ResourceWithImportState = &teamMemberResource{}
)

type teamMemberResource struct{ c *client.Client }

func newTeamMemberResource() resource.Resource { return &teamMemberResource{} }

type teamMemberModel struct {
	ID     types.String `tfsdk:"id"`
	TeamID types.String `tfsdk:"team_id"`
	UserID types.String `tfsdk:"user_id"`
}

func (r *teamMemberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_team_member"
}

func (r *teamMemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages membership of a tenant user in a local Strataplane team. Import using `<team_id>/<user_id>`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Composite identifier `<team_id>/<user_id>`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"team_id": schema.StringAttribute{
				Required:      true,
				Description:   "UUID of the local team.",
				Validators:    []validator.String{stringvalidator.RegexMatches(uuidRegex, "must be a UUID")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"user_id": schema.StringAttribute{
				Required:      true,
				Description:   "UUID of the user.",
				Validators:    []validator.String{stringvalidator.RegexMatches(uuidRegex, "must be a UUID")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
		},
	}
}

func (r *teamMemberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *teamMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan teamMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	teamID := plan.TeamID.ValueString()
	userID := plan.UserID.ValueString()
	if err := r.c.AddTeamMember(ctx, teamID, userID); err != nil {
		resp.Diagnostics.AddError("Add team member failed", err.Error())
		return
	}
	plan.ID = types.StringValue(teamID + "/" + userID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *teamMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state teamMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	teamID := state.TeamID.ValueString()
	userID := state.UserID.ValueString()
	team, _, err := r.c.GetTeam(ctx, teamID)
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read team member failed", err.Error())
		return
	}
	found := false
	for _, member := range team.Members {
		if member.ID == userID {
			found = true
			break
		}
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	state.ID = types.StringValue(teamID + "/" + userID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *teamMemberResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_team_member attributes require replacement.")
}

func (r *teamMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state teamMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.RemoveTeamMember(ctx, state.TeamID.ValueString(), state.UserID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Remove team member failed", err.Error())
	}
}

func (r *teamMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	teamID, userID, err := splitPair(strings.TrimSpace(req.ID), "<team_id>/<user_id>")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), teamID+"/"+userID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("team_id"), teamID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), userID)...)
}

// ===========================================================================
// strataplane_service_account
// ===========================================================================

var (
	_ resource.Resource                = &serviceAccountResource{}
	_ resource.ResourceWithImportState = &serviceAccountResource{}
)

type serviceAccountResource struct{ c *client.Client }

func newServiceAccountResource() resource.Resource { return &serviceAccountResource{} }

type serviceAccountModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Owner       types.String `tfsdk:"owner"`
	CreatedAt   types.String `tfsdk:"created_at"`
}

func (r *serviceAccountResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service_account"
}

func (r *serviceAccountResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Strataplane service account for CI/CD and automation. Deleting the service account also revokes its API tokens and role bindings. Import by UUID or name.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Service account UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Unique service account name within the tenant.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString(""),
				Description:   "Optional human-readable description.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"owner": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional owning team slug.",
				Validators:    []validator.String{stringvalidator.RegexMatches(slugRegex, "must be a valid team slug")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "RFC 3339 creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *serviceAccountResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *serviceAccountResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan serviceAccountModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	desc := plan.Description.ValueString()
	created, err := r.c.CreateServiceAccount(ctx, client.ServiceAccountCreate{
		Name:        plan.Name.ValueString(),
		Description: &desc,
		Owner:       optionalStringPtr(plan.Owner),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create service account failed", err.Error())
		return
	}
	plan.ID = types.StringValue(created.ID)
	plan.Name = types.StringValue(created.Name)
	plan.Description = types.StringValue(created.Description)
	plan.Owner = stringPtrToValue(created.Owner)
	plan.CreatedAt = types.StringValue(created.CreatedAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serviceAccountResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state serviceAccountModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sa, err := r.findServiceAccount(ctx, state.ID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Read service account failed", err.Error())
		return
	}
	state.ID = types.StringValue(sa.ID)
	state.Name = types.StringValue(sa.Name)
	state.Description = types.StringValue(sa.Description)
	state.Owner = stringPtrToValue(sa.Owner)
	state.CreatedAt = types.StringValue(sa.CreatedAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *serviceAccountResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_service_account attributes require replacement.")
}

func (r *serviceAccountResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state serviceAccountModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteServiceAccount(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete service account failed", err.Error())
	}
}

func (r *serviceAccountResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	sa, err := r.findServiceAccount(ctx, strings.TrimSpace(req.ID))
	if err != nil {
		resp.Diagnostics.AddError("Import service account failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), sa.ID)...)
}

func (r *serviceAccountResource) findServiceAccount(ctx context.Context, idOrName string) (*client.ServiceAccount, error) {
	items, err := r.c.ListServiceAccounts(ctx)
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

// ===========================================================================
// strataplane_api_token
// ===========================================================================

var (
	_ resource.Resource                = &apiTokenResource{}
	_ resource.ResourceWithImportState = &apiTokenResource{}
)

type apiTokenResource struct{ c *client.Client }

func newAPITokenResource() resource.Resource { return &apiTokenResource{} }

type apiTokenModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	ServiceAccountID types.String `tfsdk:"service_account_id"`
	Roles            types.Set    `tfsdk:"roles"`
	ExpiresAt        types.String `tfsdk:"expires_at"`
	RotateTrigger    types.String `tfsdk:"rotate_trigger"`
	Prefix           types.String `tfsdk:"prefix"`
	Token            types.String `tfsdk:"token"`
	Revoked          types.Bool   `tfsdk:"revoked"`
}

func (r *apiTokenResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_token"
}

func (r *apiTokenResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Strataplane API token (`spk_...`). The plaintext `token` is returned once at creation and stored in OpenTofu state — enable OpenTofu native `encryption {}` when managing tokens. Revoked tokens are removed from state on refresh. Import by token UUID (plaintext `token` remains null after import).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Token UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Descriptive token name.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"service_account_id": schema.StringAttribute{
				Optional:      true,
				Description:   "UUID of the service account to issue the token for (omit for the authenticated principal).",
				Validators:    []validator.String{stringvalidator.RegexMatches(uuidRegex, "must be a UUID")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"roles": schema.SetAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Description: "Optional role subset restricting the token (`viewer`, `author`, `approver`, `operator`, `secret-admin`, `admin`). Omit to inherit all roles of the owner.",
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(stringvalidator.OneOf("viewer", "author", "approver", "operator", "secret-admin", "admin")),
				},
				PlanModifiers: []planmodifier.Set{setplanmodifier.RequiresReplace()},
			},
			"expires_at": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional RFC 3339 expiration timestamp.",
				Validators:    []validator.String{rfc3339Validator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"rotate_trigger": schema.StringAttribute{
				Optional:      true,
				Description:   "Arbitrary string; changing this value revokes and recreates the token.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"prefix": schema.StringAttribute{
				Computed:      true,
				Description:   "Non-secret token prefix for identification.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"token": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				Description:   "One-time plaintext API token (`spk_...`). Only populated on creation.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"revoked": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the token has been revoked.",
			},
		},
	}
}

func (r *apiTokenResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *apiTokenResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan apiTokenModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	roles := stringSetToSlice(ctx, plan.Roles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.c.CreateAPIToken(ctx, client.APITokenCreate{
		Name:             plan.Name.ValueString(),
		ServiceAccountID: optionalStringPtr(plan.ServiceAccountID),
		Roles:            roles,
		ExpiresAt:        optionalStringPtr(plan.ExpiresAt),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create API token failed", err.Error())
		return
	}
	plan.ID = types.StringValue(created.ID)
	plan.Name = types.StringValue(created.Name)
	plan.Prefix = types.StringValue(created.Prefix)
	plan.Token = types.StringValue(created.Token)
	plan.Revoked = types.BoolValue(created.Revoked)
	plan.Roles = sliceToStringSet(ctx, created.Roles, &resp.Diagnostics)
	plan.ExpiresAt = stringPtrToValue(created.ExpiresAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *apiTokenResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state apiTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := r.c.ListAPITokens(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read API token failed", err.Error())
		return
	}
	for i := range items {
		if items[i].ID == state.ID.ValueString() {
			if items[i].Revoked {
				resp.State.RemoveResource(ctx)
				return
			}
			state.Name = types.StringValue(items[i].Name)
			state.Prefix = types.StringValue(items[i].Prefix)
			state.Revoked = types.BoolValue(items[i].Revoked)
			state.Roles = sliceToStringSet(ctx, items[i].Roles, &resp.Diagnostics)
			state.ExpiresAt = stringPtrToValue(items[i].ExpiresAt)
			if items[i].Owner.Kind == "service" && state.ServiceAccountID.IsNull() {
				state.ServiceAccountID = types.StringValue(items[i].Owner.ID)
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *apiTokenResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_api_token attributes require replacement.")
}

func (r *apiTokenResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state apiTokenModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.RevokeAPIToken(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Revoke API token failed", err.Error())
	}
}

func (r *apiTokenResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ===========================================================================
// strataplane_role_binding
// ===========================================================================

var (
	_ resource.Resource                   = &roleBindingResource{}
	_ resource.ResourceWithImportState    = &roleBindingResource{}
	_ resource.ResourceWithValidateConfig = &roleBindingResource{}
)

type roleBindingResource struct{ c *client.Client }

func newRoleBindingResource() resource.Resource { return &roleBindingResource{} }

type roleBindingModel struct {
	ID                types.String `tfsdk:"id"`
	SubjectKind       types.String `tfsdk:"subject_kind"`
	SubjectID         types.String `tfsdk:"subject_id"`
	Role              types.String `tfsdk:"role"`
	ScopeTenant       types.Bool   `tfsdk:"scope_tenant"`
	ScopeOwner        types.String `tfsdk:"scope_owner"`
	ScopeSelectorJSON types.String `tfsdk:"scope_selector_json"`
	ExpiresAt         types.String `tfsdk:"expires_at"`
	ReviewDue         types.String `tfsdk:"review_due"`
	CreatedAt         types.String `tfsdk:"created_at"`
	Expired           types.Bool   `tfsdk:"expired"`
	Due               types.Bool   `tfsdk:"due"`
}

func (r *roleBindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role_binding"
}

func (r *roleBindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a Cedar RBAC role binding in a Strataplane tenant. Exactly one of `scope_tenant = true`, `scope_owner`, or `scope_selector_json` must be configured. Import by binding UUID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Role binding UUID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"subject_kind": schema.StringAttribute{
				Required:      true,
				Description:   "Subject kind (`user` or `team`; `user` includes service accounts).",
				Validators:    []validator.String{stringvalidator.OneOf("user", "team")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"subject_id": schema.StringAttribute{
				Required:      true,
				Description:   "UUID of the user, service account, or team.",
				Validators:    []validator.String{stringvalidator.RegexMatches(uuidRegex, "must be a UUID")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"role": schema.StringAttribute{
				Required:      true,
				Description:   "Role granted (`viewer`, `author`, `approver`, `operator`, `secret-admin`, or `admin`).",
				Validators:    []validator.String{stringvalidator.OneOf("viewer", "author", "approver", "operator", "secret-admin", "admin")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"scope_tenant": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Default:       booldefault.StaticBool(false),
				Description:   "Set to `true` to grant the role across the whole tenant (required for `admin`).",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"scope_owner": schema.StringAttribute{
				Optional:      true,
				Description:   "Grant the role over objects and hosts owned by this team slug.",
				Validators:    []validator.String{stringvalidator.RegexMatches(slugRegex, "must be a valid team slug")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"scope_selector_json": schema.StringAttribute{
				Optional:      true,
				Description:   "Grant the role over hosts matching this JSON label selector (`{\"matchLabels\":{...},\"matchExpressions\":[...]}`).",
				Validators:    []validator.String{jsonObjectValidator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"expires_at": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional RFC 3339 timestamp after which the binding grants nothing.",
				Validators:    []validator.String{rfc3339Validator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"review_due": schema.StringAttribute{
				Optional:      true,
				Description:   "Optional RFC 3339 timestamp when the binding is due for access review.",
				Validators:    []validator.String{rfc3339Validator{}},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"created_at": schema.StringAttribute{
				Computed:      true,
				Description:   "RFC 3339 creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"expired": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the binding has expired.",
			},
			"due": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the binding is past its `review_due` timestamp.",
			},
		},
	}
}

func (r *roleBindingResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg roleBindingModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.ScopeTenant.IsUnknown() || cfg.ScopeOwner.IsUnknown() || cfg.ScopeSelectorJSON.IsUnknown() {
		return
	}
	count := 0
	if !cfg.ScopeTenant.IsNull() && cfg.ScopeTenant.ValueBool() {
		count++
	}
	if !cfg.ScopeOwner.IsNull() && cfg.ScopeOwner.ValueString() != "" {
		count++
	}
	if !cfg.ScopeSelectorJSON.IsNull() && cfg.ScopeSelectorJSON.ValueString() != "" {
		count++
	}
	if count != 1 {
		resp.Diagnostics.AddError(
			"Invalid role binding scope",
			"Exactly one of `scope_tenant = true`, `scope_owner`, or `scope_selector_json` must be specified.",
		)
	}
	if !cfg.Role.IsNull() && !cfg.Role.IsUnknown() && cfg.Role.ValueString() == "admin" && (cfg.ScopeTenant.IsNull() || !cfg.ScopeTenant.ValueBool()) {
		resp.Diagnostics.AddAttributeError(
			path.Root("scope_tenant"),
			"Admin role requires tenant scope",
			"The `admin` role must be bound with `scope_tenant = true`.",
		)
	}
}

func (r *roleBindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureClient(req.ProviderData, &resp.Diagnostics)
}

func (r *roleBindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan roleBindingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var scope client.RoleBindingScope
	switch {
	case plan.ScopeTenant.ValueBool():
		t := true
		scope.Tenant = &t
	case !plan.ScopeOwner.IsNull() && plan.ScopeOwner.ValueString() != "":
		o := plan.ScopeOwner.ValueString()
		scope.Owner = &o
	case !plan.ScopeSelectorJSON.IsNull() && plan.ScopeSelectorJSON.ValueString() != "":
		scope.Selector = json.RawMessage(plan.ScopeSelectorJSON.ValueString())
	}
	created, err := r.c.CreateRoleBinding(ctx, client.RoleBindingCreate{
		SubjectKind: plan.SubjectKind.ValueString(),
		SubjectID:   plan.SubjectID.ValueString(),
		Role:        plan.Role.ValueString(),
		Scope:       scope,
		ExpiresAt:   optionalStringPtr(plan.ExpiresAt),
		ReviewDue:   optionalStringPtr(plan.ReviewDue),
	})
	if err != nil {
		resp.Diagnostics.AddError("Create role binding failed", err.Error())
		return
	}
	applyRoleBindingToModel(&plan, created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *roleBindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state roleBindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := r.c.ListRoleBindings(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Read role binding failed", err.Error())
		return
	}
	for i := range items {
		if items[i].ID == state.ID.ValueString() {
			applyRoleBindingToModel(&state, &items[i])
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *roleBindingResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update unsupported", "strataplane_role_binding attributes require replacement.")
}

func (r *roleBindingResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state roleBindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.DeleteRoleBinding(ctx, state.ID.ValueString()); err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Delete role binding failed", err.Error())
	}
}

func (r *roleBindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func applyRoleBindingToModel(m *roleBindingModel, b *client.RoleBinding) {
	m.ID = types.StringValue(b.ID)
	m.SubjectKind = types.StringValue(b.SubjectKind)
	m.SubjectID = types.StringValue(b.SubjectID)
	m.Role = types.StringValue(b.Role)
	m.ScopeTenant = types.BoolValue(b.Scope.Tenant != nil && *b.Scope.Tenant)
	m.ScopeOwner = stringPtrToValue(b.Scope.Owner)
	if len(b.Scope.Selector) > 0 && string(b.Scope.Selector) != "null" {
		m.ScopeSelectorJSON = preserveJSONIfEqual(m.ScopeSelectorJSON, b.Scope.Selector)
	} else {
		m.ScopeSelectorJSON = types.StringNull()
	}
	m.ExpiresAt = stringPtrToValue(b.ExpiresAt)
	m.ReviewDue = stringPtrToValue(b.ReviewDue)
	m.CreatedAt = types.StringValue(b.CreatedAt)
	m.Expired = types.BoolValue(b.Expired)
	m.Due = types.BoolValue(b.Due)
}
