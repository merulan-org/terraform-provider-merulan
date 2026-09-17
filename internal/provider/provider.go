// Package provider implements the Merulan OpenTofu / Terraform provider using
// the Terraform Plugin Framework. This file is the SCAFFOLD: it declares the
// provider configuration schema and resolves it into a ProviderConfig that
// later tasks (the HTTP client, data sources, and the
// merulan_template_installation resource) plug into via the standard
// ResourceData / DataSourceData seam.
package provider

import (
	"context"
	"fmt"
	"net/url"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// Environment-variable fallbacks for each provider attribute. Configuring the
// token via the environment keeps the secret out of HCL, state, and logs.
const (
	envBaseURL     = "MERULAN_BASE_URL"
	envToken       = "MERULAN_TOKEN" //nolint:gosec // env var name, not a credential
	envWorkspaceID = "MERULAN_DEFAULT_WORKSPACE_ID"

	// There is no implicit origin for a public provider. The caller selects the
	// exact API deployment through configuration or the environment.
	defaultBaseURL = ""
)

// merulanProvider is the provider.Provider implementation.
type merulanProvider struct {
	version string
}

// Ensure the implementation satisfies the framework interface.
var _ provider.Provider = (*merulanProvider)(nil)

// New returns the provider factory the plugin server serves.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &merulanProvider{version: version}
	}
}

// merulanProviderModel maps the provider configuration block to Go values.
type merulanProviderModel struct {
	BaseURL            types.String `tfsdk:"base_url"`
	Token              types.String `tfsdk:"token"`
	DefaultWorkspaceID types.String `tfsdk:"default_workspace_id"`
}

// ProviderConfig is the resolved, validated provider configuration. It is the
// internal intermediate Configure builds before constructing the API client; it
// is no longer the published artifact. The token is held here only in memory to
// hand to the client constructor and is never written to Terraform state or logs.
type ProviderConfig struct {
	BaseURL            string
	Token              string
	DefaultWorkspaceID string
}

func (p *merulanProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "merulan"
	resp.Version = p.version
}

func (p *merulanProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage Merulan template installations as portable OpenTofu / Terraform configuration. " +
			"The provider is a client of the Merulan HTTP API, never a direct database client.",
		Attributes: map[string]schema.Attribute{
			"base_url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Base URL of the Merulan API, including its `/api/v1` basePath. " +
					"Set this attribute or the `" + envBaseURL + "` environment variable; there is no default origin.",
			},
			"token": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				MarkdownDescription: "API token / key used to authenticate to the Merulan API. " +
					"Falls back to the `" + envToken + "` environment variable. " +
					"This value is sensitive, config-only, and is never persisted to state or logs.",
			},
			"default_workspace_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Default Merulan workspace id used when a resource does not specify one. " +
					"Falls back to the `" + envWorkspaceID + "` environment variable.",
			},
		},
	}
}

// Configure resolves config + environment fallbacks, validates the base URL,
// builds the Merulan API client, and publishes that client on ResourceData /
// DataSourceData.
//
// SEAM: resources and data sources added by later tasks pull a ready
// *client.Client from req.ProviderData (type-assert to *client.Client). The
// client holds the bearer token in memory only — it is never written to state
// or logs.
func (p *merulanProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg merulanProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	baseURL := firstNonEmpty(stringValue(cfg.BaseURL), os.Getenv(envBaseURL), defaultBaseURL)
	if baseURL == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("base_url"),
			"Missing Merulan base_url",
			"Set base_url or MERULAN_BASE_URL to the Merulan API base URL, including /api/v1.",
		)
		return
	}
	if err := validateBaseURL(baseURL); err != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("base_url"),
			"Invalid Merulan base_url",
			err.Error(),
		)
		return
	}

	token := firstNonEmpty(stringValue(cfg.Token), os.Getenv(envToken))
	workspaceID := firstNonEmpty(stringValue(cfg.DefaultWorkspaceID), os.Getenv(envWorkspaceID))

	providerConfig := ProviderConfig{
		BaseURL:            baseURL,
		Token:              token,
		DefaultWorkspaceID: workspaceID,
	}

	apiClient, err := client.New(client.Config{
		BaseURL:            providerConfig.BaseURL,
		Token:              providerConfig.Token,
		DefaultWorkspaceID: providerConfig.DefaultWorkspaceID,
	})
	if err != nil {
		// validateBaseURL already passed, so this is defensive; surface it on the
		// base_url attribute without leaking the token.
		resp.Diagnostics.AddAttributeError(
			path.Root("base_url"),
			"Could not construct the Merulan API client",
			err.Error(),
		)
		return
	}

	resp.ResourceData = apiClient
	resp.DataSourceData = apiClient
}

// Resources registers the provider's managed resources by consuming the SOLE
// surface catalog (surface_catalog.go). No second registration list exists:
// adding or removing a resource is a catalog edit, which the surface tests
// hold in lockstep with the generated manifest, docs, and README block.
func (p *merulanProvider) Resources(_ context.Context) []func() resource.Resource {
	var out []func() resource.Resource
	for _, entry := range SurfaceCatalog() {
		if entry.Kind == SurfaceKindResource {
			out = append(out, entry.NewResource)
		}
	}
	return out
}

// DataSources registers the provider's read-only data sources by consuming the
// SOLE surface catalog (surface_catalog.go), exactly like Resources().
func (p *merulanProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	var out []func() datasource.DataSource
	for _, entry := range SurfaceCatalog() {
		if entry.Kind == SurfaceKindDataSource {
			out = append(out, entry.NewDataSource)
		}
	}
	return out
}

// stringValue returns the underlying string of a config attribute, treating
// null/unknown as empty so env fallback can take over.
func stringValue(v types.String) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return v.ValueString()
}

// firstNonEmpty returns the first non-empty string from the provided values.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// validateBaseURL enforces that the base URL is an absolute http(s) URL with a
// host. This catches the common misconfiguration of a bare host or a wrong
// scheme before any request is attempted.
func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("could not be parsed as a URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("must use the http or https scheme, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("must include a host (for example https://api-v1.merulan.com/api/v1), got %q", raw)
	}
	return nil
}
