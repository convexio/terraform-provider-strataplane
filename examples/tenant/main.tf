terraform {
  required_version = ">= 1.12.0"

  required_providers {
    strataplane = {
      source = "convexio/strataplane"
    }
  }

  encryption {
    key_provider "pbkdf2" "state" {
      passphrase = var.state_encryption_passphrase
    }
    method "aes_gcm" "state" {
      keys = key_provider.pbkdf2.state
    }
    state {
      method   = method.aes_gcm.state
      enforced = true
    }
    plan {
      method   = method.aes_gcm.state
      enforced = true
    }
  }
}

variable "state_encryption_passphrase" {
  type      = string
  sensitive = true
}

variable "strataplane_token" {
  type      = string
  sensitive = true
}

variable "vm_ingest_password" {
  type      = string
  sensitive = true
}

provider "strataplane" {
  endpoint = "https://app.strataplane.com"
  token    = var.strataplane_token
}

data "strataplane_tenant" "this" {}

resource "strataplane_team" "ops" {
  slug         = "home-ops"
  display_name = "Home Operations"
}

resource "strataplane_service_account" "spec_sync" {
  name        = "spec-sync"
  description = "CI automation for Strataplane spec change sets"
  owner       = strataplane_team.ops.slug
}

resource "strataplane_role_binding" "spec_sync_author" {
  subject_kind = "user"
  subject_id   = strataplane_service_account.spec_sync.id
  role         = "author"
  scope_owner  = strataplane_team.ops.slug
}

resource "strataplane_api_token" "spec_sync" {
  name               = "spec-sync-ci"
  service_account_id = strataplane_service_account.spec_sync.id
  roles              = ["author"]
  rotate_trigger     = "2026-q4"
}

resource "strataplane_enrollment_token" "linux_telegraf" {
  name              = "linux-servers-telegraf"
  agent_kind        = "telegraf"
  host_kind         = "server"
  host_availability = "always_on"
  owner             = strataplane_team.ops.slug
  labels = {
    platform    = "linux"
    device_role = "server"
  }
}

resource "strataplane_secret_version" "vm_ingest" {
  secret_name      = "vm_ingest_password"
  value_wo         = var.vm_ingest_password
  value_wo_version = 1
  comment          = "Managed via OpenTofu write-only secret push"
}
