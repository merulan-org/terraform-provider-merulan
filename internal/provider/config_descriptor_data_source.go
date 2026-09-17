package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// configDescriptorDataSource implements the three provider/channel config-descriptor
// data sources — merulan_sender_identity, merulan_provider_connection, and
// merulan_channel_config. All three project the SAME unified, secret-free
// ConfigDescriptor read-model; they differ only by the descriptor `type` discriminator
// they read and assert. Rather than three divergent per-kind data sources (a smell), one
// struct is parameterized by resourceType — the kind is config, not branched code. Like
// every part of the provider it is an API client only: the read goes over HTTP via the
// configured *client.Client (bearer token + workspace header), never touches Postgres,
// and exposes NO secret-shaped attribute (the descriptor carries only ids, not secrets).
type configDescriptorDataSource struct {
	client *client.Client
	// resourceType is BOTH the metadata suffix (merulan_<resourceType>) and the
	// descriptor `type` discriminator the read must match. The two axes coincide for all
	// three descriptor kinds (sender_identity / provider_connection / channel_config), so
	// one field drives both, keeping the data sources a single code path.
	resourceType string
}

// Interface assertions: each data source is configurable (pulls the shared API client
// from provider data via the standard DataSourceData seam).
var (
	_ datasource.DataSource              = (*configDescriptorDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*configDescriptorDataSource)(nil)
)

// NewSenderIdentityDataSource is the factory for merulan_sender_identity (a redacted
// reference to a mailbox sender identity).
func NewSenderIdentityDataSource() datasource.DataSource {
	return &configDescriptorDataSource{resourceType: "sender_identity"}
}

// NewProviderConnectionDataSource is the factory for merulan_provider_connection (a
// redacted reference to a connected provider account).
func NewProviderConnectionDataSource() datasource.DataSource {
	return &configDescriptorDataSource{resourceType: "provider_connection"}
}

// NewChannelConfigDataSource is the factory for merulan_channel_config (a redacted
// reference to a channel/webhook endpoint config).
func NewChannelConfigDataSource() datasource.DataSource {
	return &configDescriptorDataSource{resourceType: "channel_config"}
}

// configDescriptorDataSourceModel maps the shared descriptor schema to Go values. id is
// the required input (the composite `<type>:<sourceId>` descriptor id); workspace_id is
// the optional workspace scope; the rest are computed read-back attributes. No field is
// secret-shaped — external_credential_ref_ids carries reference IDS only.
type configDescriptorDataSourceModel struct {
	ID                       types.String `tfsdk:"id"`
	WorkspaceID              types.String `tfsdk:"workspace_id"`
	Type                     types.String `tfsdk:"type"`
	Alias                    types.String `tfsdk:"alias"`
	Label                    types.String `tfsdk:"label"`
	ProviderType             types.String `tfsdk:"provider_type"`
	Engine                   types.String `tfsdk:"engine"`
	Status                   types.String `tfsdk:"status"`
	Labels                   types.List   `tfsdk:"labels"`
	CapabilityFlags          types.List   `tfsdk:"capability_flags"`
	ExternalCredentialRefIds types.List   `tfsdk:"external_credential_ref_ids"`
	GeneratedAt              types.String `tfsdk:"generated_at"`
	VerifiedAt               types.String `tfsdk:"verified_at"`
	ExpiresAt                types.String `tfsdk:"expires_at"`
	StaleReason              types.String `tfsdk:"stale_reason"`
	CapabilityVersion        types.String `tfsdk:"capability_version"`
}

func (d *configDescriptorDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + d.resourceType
}

func (d *configDescriptorDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: fmt.Sprintf(
			"Read-only, secret-free reference to a Merulan %s config descriptor (its redacted "+
				"projection over a server-owned config source). The read is scoped to the configured "+
				"workspace and bearer token; it never returns a raw API key, OAuth token, SMTP password, "+
				"private key, or provider payload — only ids, status, capability flags, freshness "+
				"timestamps, and opaque external-credential reference ids.",
			d.resourceType,
		),
		Attributes: configDescriptorSchemaAttributes(),
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early call),
// so it returns quietly; a wrong type is a provider bug and is surfaced.
func (d *configDescriptorDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected provider data type",
			fmt.Sprintf("Expected *client.Client, got %T. This is a bug in the Merulan provider.", req.ProviderData),
		)
		return
	}
	d.client = c
}

// Read inspects the requested descriptor by its composite id. The read goes through the
// configured client (bearer token + workspace header). A missing/malformed id (404) is
// surfaced as an operator-actionable diagnostic. The returned descriptor's `type` MUST
// match this data source's expected kind — otherwise the operator pointed the wrong data
// source at the id, and a clean diagnostic names both the expected and actual kind.
func (d *configDescriptorDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var config configDescriptorDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := config.ID.ValueString()

	workspaceID := ""
	if !config.WorkspaceID.IsNull() && !config.WorkspaceID.IsUnknown() {
		workspaceID = config.WorkspaceID.ValueString()
	}

	descriptor, err := d.client.GetConfigDescriptor(ctx, id, workspaceID)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.Diagnostics.AddError(
				"Config descriptor not found",
				fmt.Sprintf(
					"The Merulan API reports no %s config descriptor with id %q in the configured "+
						"workspace. Confirm the composite id (<type>:<sourceId>) and the workspace_id.",
					d.resourceType, id,
				),
			)
			return
		}
		resp.Diagnostics.Append(d.client.Diagnostics(err)...)
		return
	}

	// Assert the descriptor kind matches this data source. A provider_connection id read
	// through merulan_sender_identity is an operator error, not a silent type-confusion.
	if descriptor.Type != d.resourceType {
		resp.Diagnostics.AddError(
			"Config descriptor type mismatch",
			fmt.Sprintf(
				"merulan_%s expects a %q descriptor, but id %q resolved to a %q descriptor. "+
					"Use the merulan_%s data source to read that id.",
				d.resourceType, d.resourceType, id, descriptor.Type, descriptor.Type,
			),
		)
		return
	}

	resp.Diagnostics.Append(applyConfigDescriptor(ctx, &config, descriptor)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}

// ---------------------------------------------------------------------------
// Shared descriptor schema + mapper — ONE definition the three data sources reuse so
// they cannot diverge (mirrors the construct_counts shared-schema pattern).
// ---------------------------------------------------------------------------

// configDescriptorSchemaAttributes is the shared attribute map for every config
// descriptor data source: the required composite id, the optional workspace scope, and
// the computed, secret-free read-back fields. No attribute is Sensitive and no attribute
// name is secret-shaped — external_credential_ref_ids carries reference ids only.
func configDescriptorSchemaAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Required: true,
			MarkdownDescription: "Composite descriptor id (`<type>:<sourceId>`, for example " +
				"`sender_identity:00000000-0000-0000-0000-000000000001`).",
		},
		"workspace_id": schema.StringAttribute{
			Optional: true,
			MarkdownDescription: "Workspace to scope the descriptor read to. Falls back to the " +
				"provider's default_workspace_id when omitted.",
		},
		"type": schema.StringAttribute{
			Computed: true,
			MarkdownDescription: "Descriptor kind: `sender_identity`, `provider_connection`, or " +
				"`channel_config`. Always equals the data source's own kind.",
		},
		"alias": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Operator-facing alias (the source row's email/url stem). Null when unset.",
		},
		"label": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Human label (email / url / provider name) — never a secret.",
		},
		"provider_type": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Provider or channel type (`google` / `smtp` / `linkedin` / `webhook` / …).",
		},
		"engine": schema.StringAttribute{
			Computed: true,
			MarkdownDescription: "Auth-ownership axis for a provider_connection (`direct` / `operated` / " +
				"`brokered`). Null for other descriptor kinds.",
		},
		"status": schema.StringAttribute{
			Computed: true,
			MarkdownDescription: "Redacted, server-derived status (`active` / `unverified` / `pending` / " +
				"`stale` / `revoked` / `error` / `disabled`). Only `active` is fresh.",
		},
		"labels": schema.ListAttribute{
			Computed:            true,
			ElementType:         types.StringType,
			MarkdownDescription: "Free-form, non-secret tags (pool, kind, subscribed-event names).",
		},
		"capability_flags": schema.ListAttribute{
			Computed:            true,
			ElementType:         types.StringType,
			MarkdownDescription: "Declared capability flags (`send` / `webhook` / `sync` / …).",
		},
		"external_credential_ref_ids": schema.ListAttribute{
			Computed:            true,
			ElementType:         types.StringType,
			MarkdownDescription: "Opaque reference IDS to externally-held credential material — IDS ONLY, never a secret.",
		},
		"generated_at": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "When this descriptor snapshot was generated (server read time), ISO 8601.",
		},
		"verified_at": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "When the underlying credential/identity was last verified, ISO 8601. Null when unset.",
		},
		"expires_at": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "When the underlying credential/identity expires, ISO 8601. Null when unset.",
		},
		"stale_reason": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Why the descriptor is not fresh, when applicable. Null when fresh.",
		},
		"capability_version": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Declared capability version, when the source carries one. Null when unset.",
		},
	}
}

// applyConfigDescriptor copies a descriptor read-model into the model so state mirrors
// the server exactly. Required-on-the-wire fields map to known strings; optional fields
// the server omits (alias, engine, verified_at, expires_at, stale_reason,
// capability_version) become null so an unset value round-trips cleanly. id and
// workspace_id are the operator inputs and are left as the config carried them.
func applyConfigDescriptor(ctx context.Context, m *configDescriptorDataSourceModel, cd *client.ConfigDescriptor) diag.Diagnostics {
	var diags diag.Diagnostics

	m.ID = types.StringValue(cd.ID)
	m.Type = types.StringValue(cd.Type)
	m.Alias = stringOrNull(cd.Alias)
	m.Label = types.StringValue(cd.Label)
	m.ProviderType = types.StringValue(cd.ProviderType)
	m.Engine = stringOrNull(cd.Engine)
	m.Status = types.StringValue(cd.Status)

	labels, d := types.ListValueFrom(ctx, types.StringType, cd.Labels)
	diags.Append(d...)
	m.Labels = labels

	flags, d := types.ListValueFrom(ctx, types.StringType, cd.CapabilityFlags)
	diags.Append(d...)
	m.CapabilityFlags = flags

	refIDs, d := types.ListValueFrom(ctx, types.StringType, cd.ExternalCredentialRefIds)
	diags.Append(d...)
	m.ExternalCredentialRefIds = refIDs

	m.GeneratedAt = types.StringValue(cd.GeneratedAt)
	m.VerifiedAt = stringOrNull(cd.VerifiedAt)
	m.ExpiresAt = stringOrNull(cd.ExpiresAt)
	m.StaleReason = stringOrNull(cd.StaleReason)
	m.CapabilityVersion = stringOrNull(cd.CapabilityVersion)
	return diags
}
