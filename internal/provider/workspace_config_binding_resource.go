package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// workspaceConfigBindingResource implements merulan_workspace_config_binding: it attaches
// ONE server-owned config descriptor reference to a workspace under a unique alias, with a
// purpose and a required-capability set. Like every resource in this provider it is an API
// client only — create/read/update/import all go over HTTP via the configured
// *client.Client. The binding stores NO secret: only the descriptor reference id/type +
// alias/purpose/required-capabilities. The server upserts on (workspace, alias), so Update
// is an idempotent re-post that bumps revision; Delete is typed-unsupported (no server
// teardown endpoint).
type workspaceConfigBindingResource struct {
	client *client.Client
}

// Interface assertions: the resource is configurable (pulls the API client from provider
// data) and importable (by alias). It has a real in-place Update (re-post upsert), so it
// is NOT a plan modifier; Delete fails closed with a typed-unsupported diagnostic.
var (
	_ resource.Resource                = (*workspaceConfigBindingResource)(nil)
	_ resource.ResourceWithConfigure   = (*workspaceConfigBindingResource)(nil)
	_ resource.ResourceWithImportState = (*workspaceConfigBindingResource)(nil)
)

// NewWorkspaceConfigBindingResource is the factory the provider registers.
func NewWorkspaceConfigBindingResource() resource.Resource {
	return &workspaceConfigBindingResource{}
}

// workspaceConfigBindingModel maps the resource schema to Go values. The inputs are the
// upsert contract (descriptor_id / descriptor_type / alias / purpose / required_capabilities);
// the computed fields are server read-back (id, workspace_id, revision, timestamps). No
// field is a secret — the binding references a descriptor, it never holds credential
// material.
type workspaceConfigBindingModel struct {
	DescriptorID         types.String `tfsdk:"descriptor_id"`
	DescriptorType       types.String `tfsdk:"descriptor_type"`
	Alias                types.String `tfsdk:"alias"`
	Purpose              types.String `tfsdk:"purpose"`
	RequiredCapabilities types.List   `tfsdk:"required_capabilities"`

	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Revision    types.Int64  `tfsdk:"revision"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

func (r *workspaceConfigBindingResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_config_binding"
}

func (r *workspaceConfigBindingResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Attach a server-owned Merulan config descriptor to the configured workspace under a " +
			"unique alias, with a purpose and a required-capability set. The provider is API-only: it " +
			"upserts and reads the binding over HTTP and never writes to Postgres. Re-applying the same " +
			"alias is an idempotent server upsert that bumps revision. The binding references a descriptor " +
			"and stores NO secret. Delete is unsupported (there is no server teardown endpoint) — use " +
			"`terraform state rm` to stop managing it.",
		Attributes: map[string]schema.Attribute{
			"descriptor_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Composite id of the descriptor to bind (`<type>:<sourceId>`, for example " +
					"`sender_identity:00000000-0000-0000-0000-000000000001`).",
			},
			"descriptor_type": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Descriptor kind (`sender_identity` / `provider_connection` / " +
					"`channel_config`). Must match the descriptor_id prefix.",
			},
			"alias": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Workspace-unique alias the stack references this binding by.",
			},
			"purpose": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "What this bound config is used for (for example `newsletter_sender`).",
			},
			"required_capabilities": schema.ListAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Capability flags the descriptor must satisfy for this binding. " +
					"Defaults to an empty list (the server's default) when omitted.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			// Computed read-back fields. UseStateForUnknown keeps a refresh stable: an
			// unchanged plan reuses the prior known value instead of going unknown.
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned binding id (uuid). Also the resource's tracking id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"workspace_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Workspace the binding is attached to (resolved server-side from auth context).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"revision": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Optimistic version, bumped on every upsert of the same (workspace, alias).",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the binding was created.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the binding was last upserted server-side.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early call),
// so it returns quietly; a wrong type is a provider bug and is surfaced.
func (r *workspaceConfigBindingResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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
	r.client = c
}

// Create upserts the binding and maps the server read-model back into state. The
// workspace is resolved server-side from auth context (the provider default workspace
// header), so it is not an input. A missing required field or a descriptor_type that
// disagrees with the descriptor_id prefix surfaces the server's typed validation
// diagnostic.
func (r *workspaceConfigBindingResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan workspaceConfigBindingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	r.upsert(ctx, &plan, &resp.Diagnostics, &resp.State)
}

// Read refreshes state from the server read-model, looking the binding up by its alias. A
// 404 means the binding is gone server-side (the alias was unbound): the resource is
// removed from state so a plan recreates it. Other errors surface as diagnostics.
func (r *workspaceConfigBindingResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state workspaceConfigBindingModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	binding, err := r.client.GetWorkspaceConfigBinding(ctx, state.Alias.ValueString(), "")
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	resp.Diagnostics.Append(applyWorkspaceConfigBinding(ctx, &state, binding)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update re-posts the binding: the server upserts on (workspace, alias), so an in-place
// change is the same idempotent write as Create and bumps revision. The new server
// read-model (including the bumped revision) is mapped back into state.
func (r *workspaceConfigBindingResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan workspaceConfigBindingModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	r.upsert(ctx, &plan, &resp.Diagnostics, &resp.State)
}

// Delete is intentionally unsupported: the provider is API-only and there is no
// server-side binding teardown endpoint. Returning an error leaves the resource in state
// (it is not deleted) and calls no destructive API; the operator detaches it from
// OpenTofu management with `terraform state rm` and unbinds it server-side out of band.
func (r *workspaceConfigBindingResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError(
		"Deleting a Merulan workspace config binding through OpenTofu is not supported",
		"This provider is API-only and there is no server-side config-binding teardown endpoint, so the "+
			"binding cannot be deleted here. No change was made. To stop managing this binding with OpenTofu "+
			"without deleting anything server-side, run `terraform state rm merulan_workspace_config_binding.<name>`.",
	)
}

// ImportState adopts an existing binding into OpenTofu state by its alias. It stamps the
// alias attribute; Read then resolves the binding by that alias and populates the rest of
// state from the server read-model.
func (r *workspaceConfigBindingResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("alias"), req.ID)...)
}

// upsert builds the create/upsert request from the plan, posts it, and writes the server
// read-model into state. It is the shared body of Create and Update — both are the same
// idempotent (workspace, alias) upsert.
func (r *workspaceConfigBindingResource) upsert(ctx context.Context, plan *workspaceConfigBindingModel, diags *diag.Diagnostics, state *tfsdk.State) {
	var requiredCaps []string
	if !plan.RequiredCapabilities.IsNull() && !plan.RequiredCapabilities.IsUnknown() {
		diags.Append(plan.RequiredCapabilities.ElementsAs(ctx, &requiredCaps, false)...)
		if diags.HasError() {
			return
		}
	}

	binding, err := r.client.CreateWorkspaceConfigBinding(ctx, client.CreateWorkspaceConfigBindingRequest{
		DescriptorID:         plan.DescriptorID.ValueString(),
		DescriptorType:       plan.DescriptorType.ValueString(),
		Alias:                plan.Alias.ValueString(),
		Purpose:              plan.Purpose.ValueString(),
		RequiredCapabilities: requiredCaps,
	}, "")
	if err != nil {
		diags.Append(r.client.Diagnostics(err)...)
		return
	}

	diags.Append(applyWorkspaceConfigBinding(ctx, plan, binding)...)
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, plan)...)
}

// applyWorkspaceConfigBinding copies a server read-model into the model so state mirrors
// the server: every input echoes the server's stored value and the computed fields
// (id, workspace_id, revision, timestamps) are filled. required_capabilities is always a
// list (empty, never null) so an omitted-then-server-defaulted value round-trips cleanly.
func applyWorkspaceConfigBinding(ctx context.Context, m *workspaceConfigBindingModel, b *client.WorkspaceConfigBinding) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(b.ID)
	m.WorkspaceID = types.StringValue(b.WorkspaceID)
	m.DescriptorID = types.StringValue(b.DescriptorID)
	m.DescriptorType = types.StringValue(b.DescriptorType)
	m.Alias = types.StringValue(b.Alias)
	m.Purpose = types.StringValue(b.Purpose)

	caps, d := types.ListValueFrom(ctx, types.StringType, b.RequiredCapabilities)
	diags.Append(d...)
	m.RequiredCapabilities = caps

	m.Revision = types.Int64Value(int64(b.Revision))
	m.CreatedAt = types.StringValue(b.CreatedAt)
	m.UpdatedAt = types.StringValue(b.UpdatedAt)
	return diags
}
