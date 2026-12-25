// Package provider implements the OpenTofu/Terraform Plugin Framework provider for Strataplane.
package provider

import (
	"context"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/convexio/terraform-provider-strataplane/internal/client"
)

const (
	EnvEndpoint      = "STRATAPLANE_ENDPOINT"
	EnvToken         = "STRATAPLANE_TOKEN"
	EnvApproverToken = "STRATAPLANE_APPROVER_TOKEN"
	EnvCACert        = "STRATAPLANE_CA_CERT"
	EnvTimeout       = "STRATAPLANE_TIMEOUT"
)

type strataplaneProvider struct {
	version string
}

// New constructs a provider factory for the given build version.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &strataplaneProvider{version: version} }
}

type providerModel struct {
	Endpoint      types.String `tfsdk:"endpoint"`
	Token         types.String `tfsdk:"token"`
	ApproverToken types.String `tfsdk:"approver_token"`
	CACertFile    types.String `tfsdk:"ca_cert_file"`
	Timeout       types.String `tfsdk:"timeout"`
}

func (p *strataplaneProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "strataplane"
	resp.Version = p.version
}

func (p *strataplaneProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Declarative management of Strataplane SaaS and self-hosted tenant control-plane resources and spec files: teams, role bindings, service accounts, API tokens, enrollment tokens, trust anchors, network zones, external connections, audit sinks, assistant LLM providers, write-only secret versions, and ChangeSet-backed TOML spec bundles/files.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:    true,
				Description: "Strataplane control-plane base URL (no trailing path); defaults to $" + EnvEndpoint + " or " + client.DefaultEndpoint + ".",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Tenant-scoped Strataplane API token (spk_...); defaults to $" + EnvToken + ".",
			},
			"approver_token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Optional second human admin/approver Strataplane API token (spk_...) used to approve spec change sets when four-eyes or review policies prevent self-approval; defaults to $" + EnvApproverToken + ".",
			},
			"ca_cert_file": schema.StringAttribute{
				Optional:    true,
				Description: "Optional path to a PEM CA certificate bundle appended to system roots for self-hosted PKI; defaults to $" + EnvCACert + ".",
			},
			"timeout": schema.StringAttribute{
				Optional:    true,
				Description: "HTTP request timeout as a Go duration (e.g. 60s); defaults to $" + EnvTimeout + " or 60s.",
			},
		},
	}
}

func (p *strataplaneProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.Endpoint.IsUnknown() || m.Token.IsUnknown() || m.ApproverToken.IsUnknown() || m.CACertFile.IsUnknown() || m.Timeout.IsUnknown() {
		resp.Diagnostics.AddError("Unknown provider configuration", "endpoint, token, approver_token, ca_cert_file, and timeout must be known at plan time.")
		return
	}
	endpoint := os.Getenv(EnvEndpoint)
	token := os.Getenv(EnvToken)
	approverToken := os.Getenv(EnvApproverToken)
	caCertFile := os.Getenv(EnvCACert)
	timeoutRaw := os.Getenv(EnvTimeout)
	if !m.Endpoint.IsNull() {
		endpoint = m.Endpoint.ValueString()
	}
	if !m.Token.IsNull() {
		token = m.Token.ValueString()
	}
	if !m.ApproverToken.IsNull() {
		approverToken = m.ApproverToken.ValueString()
	}
	if !m.CACertFile.IsNull() {
		caCertFile = m.CACertFile.ValueString()
	}
	if !m.Timeout.IsNull() {
		timeoutRaw = m.Timeout.ValueString()
	}
	if endpoint == "" {
		endpoint = client.DefaultEndpoint
	}
	if token == "" {
		resp.Diagnostics.AddAttributeError(path.Root("token"), "Missing token", "Set token or $"+EnvToken+".")
	}
	var timeout time.Duration
	if timeoutRaw != "" {
		var err error
		timeout, err = time.ParseDuration(timeoutRaw)
		if err != nil || timeout <= 0 {
			resp.Diagnostics.AddAttributeError(path.Root("timeout"), "Invalid timeout", "timeout must be a positive Go duration such as 60s.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	c, err := client.New(client.Options{
		Endpoint:      endpoint,
		Token:         token,
		ApproverToken: approverToken,
		UserAgent:     "terraform-provider-strataplane/" + p.version,
		CACertFile:    caCertFile,
		Timeout:       timeout,
	})
	if err != nil {
		resp.Diagnostics.AddError("Invalid provider configuration", err.Error())
		return
	}
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *strataplaneProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newTeamResource,
		newTeamMemberResource,
		newServiceAccountResource,
		newAPITokenResource,
		newRoleBindingResource,
		newEnrollmentTokenResource,
		newTrustAnchorResource,
		newNetworkZoneResource,
		newConnectionResource,
		newAuditSinkResource,
		newAssistantProvidersResource,
		newSecretVersionResource,
		newSpecBundleResource,
		newSpecFileResource,
	}
}

func (p *strataplaneProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newTenantDataSource,
		newUsersDataSource,
		newHostsDataSource,
		newAgentsDataSource,
		newSpecFilesDataSource,
	}
}
