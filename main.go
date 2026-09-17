// Command terraform-provider-merulan is the OpenTofu / Terraform plugin entry
// point for the Merulan provider. It serves the provider over the Terraform
// plugin protocol (which OpenTofu speaks natively) so the same binary works
// under both `tofu` and `terraform`.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/merulan-org/terraform-provider-merulan/internal/provider"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

// providerAddress is the local dev address used by `dev_overrides`. Resources
// declared by this provider are addressed as merulan_* (e.g.
// merulan_template_installation).
const providerAddress = "registry.terraform.io/merulan-org/merulan"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "set to true to run the provider with support for debuggers like delve")
	flag.Parse()

	opts := providerserver.ServeOpts{
		Address: providerAddress,
		Debug:   debug,
	}

	if err := providerserver.Serve(context.Background(), provider.New(version), opts); err != nil {
		log.Fatal(err.Error())
	}
}
