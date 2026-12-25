// terraform-provider-strataplane manages Strataplane tenant bootstrap and
// control-plane resources (teams, role bindings, service accounts, API tokens,
// enrollment tokens, trust anchors, network zones, connections, audit sinks,
// assistant LLM providers, and write-only secret values) declaratively via
// OpenTofu/Terraform.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/convexio/terraform-provider-strataplane/internal/provider"
)

// version is set at build time (-ldflags "-X main.version=…").
var version = "dev"

// Address is the provider's OpenTofu registry source address.
const Address = "registry.opentofu.org/convexio/strataplane"

func main() {
	debug := flag.Bool("debug", false, "run with support for debuggers (TF_REATTACH_PROVIDERS)")
	flag.Parse()
	err := providerserver.Serve(
		context.Background(),
		provider.New(version),
		providerserver.ServeOpts{Address: Address, Debug: *debug},
	)
	if err != nil {
		log.Fatal(err)
	}
}
