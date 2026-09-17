package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// templatePackagesDataSource implements the plural merulan_template_packages data
// source: a read-only list of every template package the configured workspace can
// see. It takes no input. Like the singular source it is an API client only — the
// list goes over HTTP via the configured *client.Client (bearer token + default
// workspace header), so it is workspace/tenant scoped server-side.
type templatePackagesDataSource struct {
	client *client.Client
}

var (
	_ datasource.DataSource              = (*templatePackagesDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*templatePackagesDataSource)(nil)
)

// NewTemplatePackagesDataSource is the factory the provider registers.
func NewTemplatePackagesDataSource() datasource.DataSource {
	return &templatePackagesDataSource{}
}

// templatePackagesDataSourceModel maps the plural data-source schema to Go values.
// There is no input; packages is the computed list of available packages.
type templatePackagesDataSourceModel struct {
	Packages types.List `tfsdk:"packages"`
}

// templatePackageSummaryModel maps one element of the packages list to Go values.
type templatePackageSummaryModel struct {
	Key             types.String `tfsdk:"key"`
	Version         types.String `tfsdk:"version"`
	Name            types.String `tfsdk:"name"`
	Description     types.String `tfsdk:"description"`
	ConstructCounts types.Object `tfsdk:"construct_counts"`
	RequiredRoles   types.List   `tfsdk:"required_roles"`
}

// templatePackageSummaryAttrTypes is the attribute-type map for one packages list
// element, used to build the typed list value.
func templatePackageSummaryAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"key":              types.StringType,
		"version":          types.StringType,
		"name":             types.StringType,
		"description":      types.StringType,
		"construct_counts": types.ObjectType{AttrTypes: constructCountsAttrTypes},
		"required_roles":   types.ListType{ElemType: types.StringType},
	}
}

func (d *templatePackagesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_template_packages"
}

func (d *templatePackagesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Read-only list of the Merulan template packages the configured workspace can see. " +
			"The list is scoped to the provider's configured workspace and bearer token; the data source " +
			"installs nothing and never touches the database.",
		Attributes: map[string]schema.Attribute{
			"packages": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Every template package visible to the configured workspace.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"key": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Key of the template package.",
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
					},
				},
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet; a wrong type is a
// provider bug and is surfaced.
func (d *templatePackagesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

// Read lists the visible template packages through the configured client, so the
// list carries the bearer token + the default workspace header and is workspace
// scoped server-side.
func (d *templatePackagesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	list, err := d.client.ListTemplates(ctx)
	if err != nil {
		resp.Diagnostics.Append(d.client.Diagnostics(err)...)
		return
	}

	summaries := make([]templatePackageSummaryModel, 0, len(list.Items))
	for _, item := range list.Items {
		cc, ccDiags := constructCountsObject(ctx, item.ConstructCounts)
		resp.Diagnostics.Append(ccDiags...)
		roles, roleDiags := types.ListValueFrom(ctx, types.StringType, item.RequiredRoles)
		resp.Diagnostics.Append(roleDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		summaries = append(summaries, templatePackageSummaryModel{
			Key:             types.StringValue(item.Key),
			Version:         types.StringValue(item.Version),
			Name:            types.StringValue(item.Name),
			Description:     types.StringValue(item.Description),
			ConstructCounts: cc,
			RequiredRoles:   roles,
		})
	}

	packages, diags := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: templatePackageSummaryAttrTypes()}, summaries)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &templatePackagesDataSourceModel{Packages: packages})...)
}
