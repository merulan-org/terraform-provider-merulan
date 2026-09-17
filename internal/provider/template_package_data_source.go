package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// templatePackageDataSource implements the singular merulan_template_package data
// source: read-only inspection of ONE template package by key. Like every other
// part of the provider it is an API client only — the read goes over HTTP via the
// configured *client.Client, which carries the bearer token and the configured
// default workspace header, so the inspection is workspace/tenant scoped
// server-side. The provider never touches Postgres.
type templatePackageDataSource struct {
	client *client.Client
}

// Interface assertions: the data source is configurable (pulls the shared API
// client from provider data via the standard DataSourceData seam).
var (
	_ datasource.DataSource              = (*templatePackageDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*templatePackageDataSource)(nil)
)

// NewTemplatePackageDataSource is the factory the provider registers.
func NewTemplatePackageDataSource() datasource.DataSource {
	return &templatePackageDataSource{}
}

// templatePackageDataSourceModel maps the singular data-source schema to Go
// values. key is the required input; the rest are computed read-back attributes.
type templatePackageDataSourceModel struct {
	Key                       types.String `tfsdk:"key"`
	Version                   types.String `tfsdk:"version"`
	Name                      types.String `tfsdk:"name"`
	Description               types.String `tfsdk:"description"`
	ConstructCounts           types.Object `tfsdk:"construct_counts"`
	RequiredRoles             types.List   `tfsdk:"required_roles"`
	RequiredPermissionBundles types.List   `tfsdk:"required_permission_bundles"`
}

func (d *templatePackageDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_template_package"
}

func (d *templatePackageDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Read-only inspection of a single Merulan template package by key. The read is " +
			"scoped to the provider's configured workspace and bearer token; the data source never " +
			"installs anything and never touches the database.",
		Attributes: map[string]schema.Attribute{
			"key": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Key of the template package to inspect (for example `relationship-pull-test`).",
			},
			"version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Published version of the template package.",
			},
			"name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable name of the template package.",
			},
			"description": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Description of the template package, when the package declares one.",
			},
			"construct_counts": constructCountsSchemaAttribute(),
			"required_roles": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Entity roles the template requires to be bound before it can be installed.",
			},
			"required_permission_bundles": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Permission bundles the template requires.",
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early
// call), so it returns quietly; a wrong type is a provider bug and is surfaced.
func (d *templatePackageDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

// Read inspects the requested template package. The read goes through the
// configured client, so it carries the bearer token + the default workspace
// header and is workspace scoped server-side. A missing template package (a 404 /
// KindNotFound) is surfaced as an operator-actionable diagnostic rather than a
// generic transport error.
func (d *templatePackageDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var config templatePackageDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	key := config.Key.ValueString()
	inspection, err := d.client.InspectTemplate(ctx, key)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.Diagnostics.AddError(
				"Template package not found",
				fmt.Sprintf(
					"The Merulan API reports no template package with key %q in the configured "+
						"workspace. Confirm the key, or list the available packages with the "+
						"merulan_template_packages data source.",
					key,
				),
			)
			return
		}
		resp.Diagnostics.Append(d.client.Diagnostics(err)...)
		return
	}

	resp.Diagnostics.Append(applyInspection(ctx, &config, inspection)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}

// applyInspection copies a template inspection into the singular data-source model
// so state mirrors the server exactly.
func applyInspection(ctx context.Context, m *templatePackageDataSourceModel, ins *client.TemplateInspection) diag.Diagnostics {
	var diags diag.Diagnostics
	m.Key = types.StringValue(ins.Key)
	m.Version = types.StringValue(ins.Version)
	m.Name = types.StringValue(ins.Name)
	m.Description = types.StringValue(ins.Description)

	cc, d := constructCountsObject(ctx, ins.ConstructCounts)
	diags.Append(d...)
	m.ConstructCounts = cc

	roles, d := types.ListValueFrom(ctx, types.StringType, ins.RequiredRoles)
	diags.Append(d...)
	m.RequiredRoles = roles

	bundles, d := types.ListValueFrom(ctx, types.StringType, ins.RequiredPermissionBundles)
	diags.Append(d...)
	m.RequiredPermissionBundles = bundles
	return diags
}

// ---------------------------------------------------------------------------
// construct_counts — shared object shape across the singular and plural sources
// ---------------------------------------------------------------------------

// constructCountsModel maps the construct_counts nested object to Go values.
// All 11 fields must stay in lockstep with constructCountsAttrTypes and
// constructCountsSchemaAttribute — the framework panics at runtime if the
// three sites diverge.
type constructCountsModel struct {
	Dashboards                types.Int64 `tfsdk:"dashboards"`
	Workflows                 types.Int64 `tfsdk:"workflows"`
	Agents                    types.Int64 `tfsdk:"agents"`
	// The Terraform-facing name is the SUCCESSOR one (`tag_keys`). The inspect
	// API still emits this tally under `constructCounts.groupingAxes`, so the
	// wire struct (client.ConstructCounts.GroupingAxes) keeps the predecessor
	// name and this is the ONE place the two meet. Renaming the wire field is a
	// separate cutover: `groupingAxes` is a template-package authoring
	// vocabulary spanning the blueprint schemas, not a database relation, and
	// migration 48100 does not touch it.
	TagKeys                   types.Int64 `tfsdk:"tag_keys"`
	OntologyFunctions         types.Int64 `tfsdk:"ontology_functions"`
	OntologyActions           types.Int64 `tfsdk:"ontology_actions"`
	SignalEngineActivations   types.Int64 `tfsdk:"signal_engine_activations"`
	SignalSubscriptions       types.Int64 `tfsdk:"signal_subscriptions"`
	OntologyKinds             types.Int64 `tfsdk:"ontology_kinds"`
	OntologyFields            types.Int64 `tfsdk:"ontology_fields"`
	OntologyInterfaceBindings types.Int64 `tfsdk:"ontology_interface_bindings"`
}

// constructCountsAttrTypes is the attribute-type map for the construct_counts
// object, reused when building both the singular object and the plural list
// elements. Must list the same 11 keys as constructCountsModel and
// constructCountsSchemaAttribute.
var constructCountsAttrTypes = map[string]attr.Type{
	"dashboards":                  types.Int64Type,
	"workflows":                   types.Int64Type,
	"agents":                      types.Int64Type,
	"tag_keys":                    types.Int64Type,
	"ontology_functions":          types.Int64Type,
	"ontology_actions":            types.Int64Type,
	"signal_engine_activations":   types.Int64Type,
	"signal_subscriptions":        types.Int64Type,
	"ontology_kinds":              types.Int64Type,
	"ontology_fields":             types.Int64Type,
	"ontology_interface_bindings": types.Int64Type,
}

// constructCountsSchemaAttribute is the shared computed nested-object schema for
// construct_counts. Must list the same 11 keys as constructCountsModel and
// constructCountsAttrTypes.
func constructCountsSchemaAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Computed:            true,
		MarkdownDescription: "Per-template construct tally.",
		Attributes: map[string]schema.Attribute{
			"dashboards": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of dashboards the template defines.",
			},
			"workflows": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of workflows the template defines.",
			},
			"agents": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of agents the template defines.",
			},
			"tag_keys": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of Tag keys the template defines.",
			},
			"ontology_functions": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of ontology functions the template activates (virtual tally).",
			},
			"ontology_actions": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of ontology actions the template activates (virtual tally).",
			},
			"signal_engine_activations": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of signal-engine activations the template declares (virtual tally).",
			},
			"signal_subscriptions": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of signal subscriptions the template declares (virtual tally).",
			},
			"ontology_kinds": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of ontology party-kind declarations the template installs.",
			},
			"ontology_fields": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of ontology field definitions the template installs.",
			},
			"ontology_interface_bindings": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of ontology interface bindings the template installs.",
			},
		},
	}
}

// constructCountsObject converts the client's ConstructCounts into a typed object
// value matching constructCountsAttrTypes.
func constructCountsObject(ctx context.Context, cc client.ConstructCounts) (types.Object, diag.Diagnostics) {
	return types.ObjectValueFrom(ctx, constructCountsAttrTypes, constructCountsModel{
		Dashboards:                types.Int64Value(int64(cc.Dashboards)),
		Workflows:                 types.Int64Value(int64(cc.Workflows)),
		Agents:                    types.Int64Value(int64(cc.Agents)),
		TagKeys:                   types.Int64Value(int64(cc.GroupingAxes)),
		OntologyFunctions:         types.Int64Value(int64(cc.OntologyFunctions)),
		OntologyActions:           types.Int64Value(int64(cc.OntologyActions)),
		SignalEngineActivations:   types.Int64Value(int64(cc.SignalEngineActivations)),
		SignalSubscriptions:       types.Int64Value(int64(cc.SignalSubscriptions)),
		OntologyKinds:             types.Int64Value(int64(cc.OntologyKinds)),
		OntologyFields:            types.Int64Value(int64(cc.OntologyFields)),
		OntologyInterfaceBindings: types.Int64Value(int64(cc.OntologyInterfaceBindings)),
	})
}
