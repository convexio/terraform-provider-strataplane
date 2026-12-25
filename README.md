# terraform-provider-strataplane

Declarative OpenTofu and Terraform provider for **Strataplane** SaaS and self-hosted tenant control planes: teams, local team memberships, service accounts, scoped API tokens, Cedar RBAC role bindings, agent enrollment tokens, mTLS client-certificate trust anchors, network zones, external connections, audit log export sinks, assistant LLM providers, write-only secret versions, and ChangeSet-backed TOML spec bundles and files.

Source address: `registry.opentofu.org/convexio/strataplane` (`convexio/strataplane`).

## Boundary

This provider manages **tenant control-plane bootstrap, access governance, enrollment, external integrations, and declarative TOML spec trees** via Strataplane's `/api/v1/*` management API.

- **Managed here:** teams, local team memberships, service accounts, API tokens, Cedar role bindings, enrollment tokens, trust anchors, network zones, external connections (`inventory`, `directory`, `vault`, `cyberark`, `git`, `grafana-cloud`, `infoblox`, `grafana`, `prometheus`, `elasticsearch`, `catalog`), audit sinks, assistant LLM providers, write-only secret values for declared Secrets, and ChangeSet-backed TOML spec bundles/files (`strataplane_spec_bundle`, `strataplane_spec_file`).
- **How specs work:** `strataplane_spec_bundle` and `strataplane_spec_file` submit every edit through Strataplane's native ChangeSet API, preserving L0–L3 validation, immutable revisions, audit trail, approval policies, and rollouts. For large multi-team fleets with human review gates, `stratactl` + UI review workflows remain first-class; for IaC-driven single-tenant or bootstrap setups, `strataplane_spec_bundle` lets OpenTofu manage both tenant control-plane objects and specs together.
- **Not managed here:** operational and ephemeral state (rollouts, test/suite runs, exploration sessions, agent actions, audit events).

## Configuration

```hcl
terraform {
  required_version = ">= 1.12.0"

  required_providers {
    strataplane = {
      source = "convexio/strataplane"
    }
  }
}

provider "strataplane" {
  # Defaults to $STRATAPLANE_ENDPOINT (or https://app.strataplane.com),
  # $STRATAPLANE_TOKEN, $STRATAPLANE_APPROVER_TOKEN, $STRATAPLANE_CA_CERT,
  # and $STRATAPLANE_TIMEOUT.
  endpoint = "https://app.strataplane.com"
  token    = var.strataplane_token
}
```

## Resources

| Resource | Strataplane API | Import ID |
| --- | --- | --- |
| `strataplane_team` | `GET/POST /api/v1/teams`, `GET/PATCH/DELETE /api/v1/teams/{id}` (`If-Match`) | `<team_id>` or `<slug>` |
| `strataplane_team_member` | `PUT/DELETE /api/v1/teams/{id}/members/{user_id}` | `<team_id>/<user_id>` |
| `strataplane_service_account` | `GET/POST /api/v1/service-accounts`, `DELETE /api/v1/service-accounts/{id}` | `<service_account_id>` or `<name>` |
| `strataplane_api_token` | `GET/POST /api/v1/tokens`, `DELETE /api/v1/tokens/{id}` | `<token_id>` |
| `strataplane_role_binding` | `GET/POST /api/v1/role-bindings`, `DELETE /api/v1/role-bindings/{id}` | `<role_binding_id>` |
| `strataplane_enrollment_token` | `GET/POST /api/v1/enrollment-tokens`, `DELETE /api/v1/enrollment-tokens/{id}` | `<enrollment_token_id>` |
| `strataplane_trust_anchor` | `GET/POST /api/v1/trust-anchors`, `DELETE /api/v1/trust-anchors/{id}` | `<trust_anchor_id>` or `<name>` |
| `strataplane_network_zone` | `GET/POST /api/v1/network-zones`, `DELETE /api/v1/network-zones/{id}` | `<network_zone_id>` |
| `strataplane_connection` | `GET/POST /api/v1/connections`, `GET/PATCH/DELETE /api/v1/connections/{id}` | `<connection_id>` or `<name>` |
| `strataplane_audit_sink` | `GET/POST /api/v1/audit/sinks`, `PATCH/DELETE /api/v1/audit/sinks/{id}` | `<audit_sink_id>` |
| `strataplane_assistant_providers` | `GET/PUT /api/v1/assistant/providers` (`If-Match`) | `assistant_providers` |
| `strataplane_secret_version` | `GET /api/v1/secrets/{name}`, `POST /api/v1/secrets/{name}/versions`, `POST .../disable` | `<secret_name>` |
| `strataplane_spec_bundle` | `GET /api/v1/spec/revisions/{rev}/files`, `/api/v1/change-sets/*` (atomic ChangeSet) | `authoritative` or `<path1>,<path2>` |
| `strataplane_spec_file` | `GET /api/v1/spec/revisions/{rev}/files`, `/api/v1/change-sets/*` | `<spec_path>` |

## Data Sources

- `strataplane_tenant` — authenticated tenant metadata, limits, and current usage.
- `strataplane_users` — tenant members, optionally filtered by `query`.
- `strataplane_hosts` — fleet hosts filtered by `selector`, `kind`, `owner`, or `availability`.
- `strataplane_agents` — enrolled agent instances filtered by `selector`, `kind`, `health`, or `sync`.
- `strataplane_spec_files` — spec TOML files in a revision (`latest` by default), optionally filtered by `prefix`, `path`, `kind`, `owner`, or `agent_kind`.

## Secret Hygiene

- **Write-only inputs never enter state:** `strataplane_connection.credential_wo`, `strataplane_audit_sink.credential_wo`, `strataplane_assistant_providers.api_keys_wo`, `strataplane_secret_version.value_wo`, `strataplane_spec_bundle.staged_secrets_wo`, and `strataplane_spec_file.staged_secret_value_wo` use OpenTofu/Terraform write-only attributes (`WriteOnly: true`) paired with `*_wo_version` triggers so raw credentials never appear in state or plans.
- **One-time generated tokens:** `strataplane_api_token.token` and `strataplane_enrollment_token.token` are returned once on creation and marked `Sensitive: true`. Enable OpenTofu native `encryption {}` when managing these resources (see [examples/tenant/main.tf](examples/tenant/main.tf)).

## Build & Mirror

`mise run provider:build` (wrapping `packaging/build-terraform-provider`) builds reproducible static binaries for `linux_amd64`, `linux_arm64`, `darwin_arm64`, `darwin_amd64`, and `windows_amd64` into `dist/terraform-provider/` with registry zips, `SHA256SUMS`, manifest, and an air-gap `mirror/`.

## Testing

```bash
go test -race ./...
TF_ACC=1 TF_ACC_TERRAFORM_PATH=$(command -v tofu) go test -race -count=1 -v ./...
```
