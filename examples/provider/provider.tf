terraform {
  required_version = ">= 1.12.0"

  required_providers {
    strataplane = {
      source = "convexio/strataplane"
    }
  }
}

provider "strataplane" {
  endpoint = "https://app.strataplane.com"
  token    = var.strataplane_token
}
