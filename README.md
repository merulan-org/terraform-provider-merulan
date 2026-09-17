# Merulan provider for OpenTofu and Terraform

The provider manages Merulan Workspaces, Product installations, configuration,
and related resources through the Merulan HTTP API. It is an API client; it does
not connect to a database directly.

> This is a release candidate. `registry.terraform.io/merulan-org/merulan` is not
> available until the public release is approved and verified.

## Configuration

Set `base_url` to the Merulan API base URL including `/api/v1`, or provide
`MERULAN_BASE_URL`. There is no implicit server. Set the credential with
`MERULAN_TOKEN`; do not put a token in a `.tf` file. A resource can provide its
own Workspace ID, or use `MERULAN_DEFAULT_WORKSPACE_ID`.

```hcl
terraform {
  required_providers {
    merulan = {
      source = "registry.terraform.io/merulan-org/merulan"
    }
  }
}

provider "merulan" {
  base_url = "https://api-v1.merulan.com/api/v1"
}
```

The API authenticates requests with a bearer credential and scopes them to the
selected Workspace. See `docs/` for each resource and data source contract.

## Source and release status

The source in this candidate has no Git history or remote. It is not yet a
public release. Release artifacts, signing identity, registry installation,
and supported use require separate approval and live verification. The
provider is distributed under the PolyForm Shield License 1.0.0 in
`LICENSE`. It permits use, modification, and redistribution except to provide
a product that competes with Merulan or an affiliate's product.
