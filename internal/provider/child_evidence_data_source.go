package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// childEvidenceDataSource implements the merulan_template_installation_child_evidence
// data source: ONE page of read-only evidence over a package installation's children.
// It gives OpenTofu and operators inspectability into package-installed children
// (dashboards, workflows, agents, ontology kinds/fields, …) WITHOUT transferring
// ownership away from the package — evidence is read-only. Like every part of the
// provider it is an API client only: the read goes over HTTP via the configured
// *client.Client (bearer token + workspace header), never touches Postgres. A single
// Read returns one page; the HCL caller cursor-walks to exhaustion via next_cursor (a
// partial first page is not complete readback).
type childEvidenceDataSource struct {
	client *client.Client
}

// Interface assertions: the data source is configurable (pulls the shared API client
// from provider data via the standard DataSourceData seam).
var (
	_ datasource.DataSource              = (*childEvidenceDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*childEvidenceDataSource)(nil)
)

// NewChildEvidenceDataSource is the factory the provider registers.
func NewChildEvidenceDataSource() datasource.DataSource {
	return &childEvidenceDataSource{}
}

// childEvidenceDataSourceModel maps the data-source schema to Go values. installation_id
// is the required input; workspace_id / resource_type / page_size / cursor are optional
// inputs; items / next_cursor / has_more / evidence_digest are computed read-back.
type childEvidenceDataSourceModel struct {
	InstallationID types.String `tfsdk:"installation_id"`
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	ResourceType   types.String `tfsdk:"resource_type"`
	PageSize       types.Int64  `tfsdk:"page_size"`
	Cursor         types.String `tfsdk:"cursor"`
	Items          types.List   `tfsdk:"items"`
	NextCursor     types.String `tfsdk:"next_cursor"`
	HasMore        types.Bool   `tfsdk:"has_more"`
	EvidenceDigest types.String `tfsdk:"evidence_digest"`
}

// childEvidenceItemModel maps one element of the items list to Go values. source_hash
// and construct_hash are mutually exclusive per row (at most one present), so each is
// null when the row does not carry that hash kind.
type childEvidenceItemModel struct {
	ResourceType  types.String `tfsdk:"resource_type"`
	ResourceID    types.String `tfsdk:"resource_id"`
	ConstructKey  types.String `tfsdk:"construct_key"`
	SourceVersion types.String `tfsdk:"source_version"`
	SourceHash    types.String `tfsdk:"source_hash"`
	ConstructHash types.String `tfsdk:"construct_hash"`
	OwnerTier     types.String `tfsdk:"owner_tier"`
	DriftStatus   types.String `tfsdk:"drift_status"`
	Freshness     types.String `tfsdk:"freshness"`
}

// childEvidenceItemAttrTypes is the attribute-type map for one items list element,
// used to build the typed list value. It must list the same nine keys as
// childEvidenceItemModel and the nested object schema.
func childEvidenceItemAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"resource_type":  types.StringType,
		"resource_id":    types.StringType,
		"construct_key":  types.StringType,
		"source_version": types.StringType,
		"source_hash":    types.StringType,
		"construct_hash": types.StringType,
		"owner_tier":     types.StringType,
		"drift_status":   types.StringType,
		"freshness":      types.StringType,
	}
}

func (d *childEvidenceDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_template_installation_child_evidence"
}

func (d *childEvidenceDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Read-only, paged evidence over a Merulan template-installation's package-owned " +
			"children (dashboards, workflows, agents, ontology kinds/fields, interface bindings, …). One Read " +
			"returns a single page; walk the full set by feeding next_cursor back as cursor until has_more is " +
			"false. The read is scoped to the configured workspace and bearer token; it inspects only — it never " +
			"transfers ownership away from the package and never touches the database.",
		Attributes: map[string]schema.Attribute{
			"installation_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Id of the template installation whose child evidence to read.",
			},
			"workspace_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Workspace to scope the read to. Falls back to the provider's " +
					"default_workspace_id when omitted.",
			},
			"resource_type": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "When set, narrows the evidence to children of this resource type " +
					"(for example `dashboard`, `workflow_template`, `ontology_kind`).",
			},
			"page_size": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Maximum number of evidence rows to return in this page. The server caps the page size.",
			},
			"cursor": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Opaque cursor for the next page, taken from a prior read's next_cursor. " +
					"Omit for the first page.",
			},
			"items": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Evidence rows for this page. Each row is read-only inspection of one package-owned child.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"resource_type": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Resource type of the child (for example `dashboard`, `workflow_template`).",
						},
						"resource_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Resolved id of the child resource.",
						},
						"construct_key": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Package construct key the child was materialized from.",
						},
						"source_version": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Source version the child was stamped with at install/upgrade time.",
						},
						"source_hash": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Content hash of a stamped child. Null when the row carries a construct_hash instead.",
						},
						"construct_hash": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Content hash of a hashed construct. Null when the row carries a source_hash instead.",
						},
						"owner_tier": schema.StringAttribute{
							Computed: true,
							MarkdownDescription: "Ownership tier of the child: `platform`, `workspace_blueprint`, " +
								"`template_package`, or `operator_override`.",
						},
						"drift_status": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Drift status of the child relative to its package source.",
						},
						"freshness": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Freshness timestamp of the evidence row, ISO 8601.",
						},
					},
				},
			},
			"next_cursor": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Opaque cursor for the next page. Null when the walk is exhausted " +
					"(equivalently, has_more is false).",
			},
			"has_more": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether more evidence pages remain after this one.",
			},
			"evidence_digest": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Stable digest over the installation's full child-evidence set.",
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early
// call), so it returns quietly; a wrong type is a provider bug and is surfaced.
func (d *childEvidenceDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

// Read fetches one page of child evidence for the requested installation. The read
// goes through the configured client (bearer token + workspace header). A missing
// installation (404) is surfaced as an operator-actionable diagnostic. The page maps
// to state verbatim; the HCL caller cursor-walks to exhaustion via next_cursor.
func (d *childEvidenceDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var config childEvidenceDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	installationID := config.InstallationID.ValueString()

	workspaceID := ""
	if !config.WorkspaceID.IsNull() && !config.WorkspaceID.IsUnknown() {
		workspaceID = config.WorkspaceID.ValueString()
	}

	resourceType := ""
	if !config.ResourceType.IsNull() && !config.ResourceType.IsUnknown() {
		resourceType = config.ResourceType.ValueString()
	}

	pageSize := 0
	if !config.PageSize.IsNull() && !config.PageSize.IsUnknown() {
		pageSize = int(config.PageSize.ValueInt64())
	}

	cursor := ""
	if !config.Cursor.IsNull() && !config.Cursor.IsUnknown() {
		cursor = config.Cursor.ValueString()
	}

	page, err := d.client.GetChildEvidence(ctx, installationID, workspaceID, resourceType, pageSize, cursor)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.Diagnostics.AddError(
				"Template installation not found",
				fmt.Sprintf(
					"The Merulan API reports no template installation with id %q in the configured "+
						"workspace. Confirm the installation_id and workspace_id.",
					installationID,
				),
			)
			return
		}
		resp.Diagnostics.Append(d.client.Diagnostics(err)...)
		return
	}

	items := make([]childEvidenceItemModel, 0, len(page.Items))
	for _, it := range page.Items {
		items = append(items, childEvidenceItemModel{
			ResourceType:  types.StringValue(it.ResourceType),
			ResourceID:    types.StringValue(it.ResourceID),
			ConstructKey:  types.StringValue(it.ConstructKey),
			SourceVersion: types.StringValue(it.SourceVersion),
			SourceHash:    stringOrNull(it.SourceHash),
			ConstructHash: stringOrNull(it.ConstructHash),
			OwnerTier:     types.StringValue(it.OwnerTier),
			DriftStatus:   types.StringValue(it.DriftStatus),
			Freshness:     types.StringValue(it.Freshness),
		})
	}

	itemsList, diags := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: childEvidenceItemAttrTypes()}, items)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.Items = itemsList

	// next_cursor is null both when the server omits/nulls it and when it is empty —
	// either way the walk is exhausted for this branch.
	if page.NextCursor != nil {
		config.NextCursor = stringOrNull(*page.NextCursor)
	} else {
		config.NextCursor = types.StringNull()
	}
	config.HasMore = types.BoolValue(page.HasMore)
	config.EvidenceDigest = types.StringValue(page.EvidenceDigest)

	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}
