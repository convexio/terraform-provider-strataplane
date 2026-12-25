resource "strataplane_spec_bundle" "telemetry" {
  title         = "Household telemetry specs"
  start_rollout = true

  files = {
    for rel in fileset("${path.module}/specs", "**/*.toml") :
    rel => file("${path.module}/specs/${rel}")
  }

  # Optional write-only initial values for newly added Secret objects.
  # Subsequent secret rotations should use strataplane_secret_version.
  staged_secrets_wo = {
    victoriametrics_token = var.victoriametrics_token
  }
  staged_secrets_wo_version = 1
}
