package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// workspaceResource implements merulan_workspace: a Merulan workspace stack created
// from a bootstrap blueprint, expressed as portable OpenTofu config. Like every
// resource in this provider it is an API client only — create/read/import all go
// over HTTP via the configured *client.Client. The provider never touches Postgres,
// never updates a workspace in place (attributes are immutable), and never deletes a
// workspace server-side.
type workspaceResource struct {
	client *client.Client
}

// Interface assertions: the resource is configurable (pulls the API client from
// provider data) and importable (by workspace id OR owner_org_id/slug). It is NOT a
// plan modifier and has no in-place update — Update fails closed with a typed
// immutability diagnostic.
var (
	_ resource.Resource                = (*workspaceResource)(nil)
	_ resource.ResourceWithConfigure   = (*workspaceResource)(nil)
	_ resource.ResourceWithImportState = (*workspaceResource)(nil)
)

// NewWorkspaceResource is the factory the provider registers.
func NewWorkspaceResource() resource.Resource {
	return &workspaceResource{}
}

// workspaceModel maps the resource schema to Go values. Inputs are the create
// contract; the computed fields are server read-back (id, lifecycle/registry status,
// timestamps). No field is a secret — a workspace stack carries no credential.
type workspaceModel struct {
	Name                 types.String `tfsdk:"name"`
	Slug                 types.String `tfsdk:"slug"`
	Environment          types.String `tfsdk:"environment"`
	Region               types.String `tfsdk:"region"`
	OwnerOrgID           types.String `tfsdk:"owner_org_id"`
	BootstrapBlueprintID types.String `tfsdk:"bootstrap_blueprint_id"`

	ID                    types.String `tfsdk:"id"`
	LifecycleState        types.String `tfsdk:"lifecycle_state"`
	DefaultRegistryStatus types.String `tfsdk:"default_registry_status"`
	CreatedAt             types.String `tfsdk:"created_at"`
	UpdatedAt             types.String `tfsdk:"updated_at"`
}

func (r *workspaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace"
}

func (r *workspaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Merulan workspace stack created from a bootstrap blueprint. The provider is " +
			"API-only: it creates and reads the workspace over HTTP, never writes to Postgres, and never " +
			"deletes a workspace server-side. Workspace attributes are immutable in place — a changed input " +
			"attribute fails closed with a typed diagnostic rather than mutating the workspace.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Human-readable workspace name.",
			},
			"slug": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "URL-safe workspace slug. When omitted the server derives it from the name; " +
					"the resolved slug is recorded in state.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"environment": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional environment label (for example `production`) stored on the workspace.",
			},
			"region": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional region label (for example `us-east-1`) stored on the workspace.",
			},
			"owner_org_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Owning organization id (the tenant-root company id). Must equal the " +
					"authenticated company of the configured token.",
			},
			"bootstrap_blueprint_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Blueprint id the workspace is bootstrapped from. Required: workspace " +
					"creation in this sprint is blueprint-instantiation based, so a truly blank workspace is " +
					"not yet supported.",
			},
			// Computed read-back fields. UseStateForUnknown keeps a refresh stable: an
			// unchanged plan reuses the prior known value instead of going unknown.
			"id": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Server-assigned workspace id (uuid). Also the import id, and the value " +
					"consumed by `merulan_template_installation.workspace_id`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"lifecycle_state": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Lifecycle state of the workspace (derived; `active` for any existing workspace).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"default_registry_status": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Default registry readiness derived from the workspace-registry sidecar gate " +
					"(one of pending, unavailable, satisfied). Reads `pending`/`unavailable` until that gate lands.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the workspace was created.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the workspace was last updated server-side.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early
// call), so it returns quietly; a wrong type is a provider bug and is surfaced.
func (r *workspaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// Create posts the workspace stack and maps the server read-model back into state. A
// missing required field (name / owner_org_id / bootstrap_blueprint_id), an
// owner_org_id that is not the authenticated company, or a blueprint entitlement /
// workspace-limit failure all surface as the server's typed validation diagnostic.
func (r *workspaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan workspaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ws, err := r.client.CreateWorkspace(ctx, client.CreateWorkspaceRequest{
		Name:                 plan.Name.ValueString(),
		Slug:                 stringOrEmpty(plan.Slug),
		Environment:          stringOrEmpty(plan.Environment),
		Region:               stringOrEmpty(plan.Region),
		OwnerOrgID:           plan.OwnerOrgID.ValueString(),
		BootstrapBlueprintID: stringOrEmpty(plan.BootstrapBlueprintID),
	})
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	applyWorkspace(&plan, ws)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read refreshes state from the server read-model. A 404 means the workspace is gone
// server-side (drift): the resource is removed from state so a plan recreates it.
// Other errors surface as diagnostics.
func (r *workspaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state workspaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ws, err := r.client.GetWorkspace(ctx, state.ID.ValueString())
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	applyWorkspace(&state, ws)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is intentionally a typed-immutable failure. Workspace attributes are
// immutable and there is no server-side update or delete API, so a replace cannot
// run either (Delete is unsupported). Surfacing the immutability here gives the
// clearest apply-time diagnostic: the operator is told exactly which attributes
// cannot change in place and what to do instead, with NO mutation attempted. The
// computed lifecycle_state / default_registry_status fields change only via a Read
// refresh, never through Update.
func (r *workspaceResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError(
		"Merulan workspace attributes are immutable",
		"Changing name, slug, owner_org_id, bootstrap_blueprint_id, environment, or region on an existing "+
			"merulan_workspace in place is not supported, and there is no server-side workspace update or "+
			"delete API, so the change cannot be applied as a replacement either. No change was made. To run "+
			"with different attributes, create a new workspace (a new merulan_workspace resource). To stop "+
			"managing this workspace with OpenTofu without changing anything server-side, run "+
			"`terraform state rm merulan_workspace.<name>` and re-import or re-declare it.",
	)
}

// Delete is intentionally unsupported: the provider is API-only and must NEVER
// delete a workspace server-side. There is no workspace teardown API yet. Returning
// an error leaves the resource in state (it is not deleted) and calls no destructive
// API; an audited teardown workflow is deferred.
func (r *workspaceResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError(
		"Deleting a Merulan workspace through OpenTofu is not supported",
		"This provider is API-only and never deletes a workspace server-side — there is no workspace "+
			"teardown API, and an audited teardown workflow is deferred. To stop managing this workspace "+
			"with OpenTofu without deleting anything server-side, run "+
			"`terraform state rm merulan_workspace.<name>`.",
	)
}

// ImportState adopts an existing workspace into OpenTofu state. It accepts BOTH
// import-id forms and normalizes either to the canonical workspace UUID; Read then
// populates the rest of state from the server read-model:
//
//   - the bare workspace UUID — validated via GetWorkspace (a 404 rejects the import
//     loudly rather than letting Read silently remove the resource);
//   - the `owner_org_id/slug` alt form (two non-empty, slash-separated segments) —
//     resolved to the canonical workspace UUID via ResolveWorkspace.
//
// Both forms converge on the canonical id, so they refresh to identical state.
func (r *workspaceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	id := strings.TrimSpace(req.ID)

	if isUUID(id) {
		ws, err := r.client.GetWorkspace(ctx, id)
		if err != nil {
			r.appendImportLookupDiag(id, err, resp)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ws.ID)...)
		return
	}

	segments := strings.Split(id, "/")
	if len(segments) != 2 || segments[0] == "" || segments[1] == "" {
		resp.Diagnostics.AddError(
			"Unrecognized workspace import id",
			fmt.Sprintf(
				"The import id %q is neither a workspace id (uuid) nor the `owner_org_id/slug` alt form "+
					"(two non-empty, slash-separated segments). Import by the workspace id, or by "+
					"`<owner_org_id>/<slug>`.",
				id,
			),
		)
		return
	}

	ws, err := r.client.ResolveWorkspace(ctx, segments[0], segments[1])
	if err != nil {
		r.appendImportLookupDiag(id, err, resp)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ws.ID)...)
}

// appendImportLookupDiag renders an import lookup failure. A not-found is the common
// case — the id/slug does not resolve to a workspace the token can serve — and gets
// an operator-actionable message; anything else surfaces as the client diagnostic.
func (r *workspaceResource) appendImportLookupDiag(importID string, err error, resp *resource.ImportStateResponse) {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
		resp.Diagnostics.AddError(
			"No workspace matches the import id",
			fmt.Sprintf(
				"No workspace was found for import id %q. Confirm the workspace id, or the "+
					"`owner_org_id/slug` pair, and that the configured token can serve that workspace's "+
					"company.",
				importID,
			),
		)
		return
	}
	resp.Diagnostics.Append(r.client.Diagnostics(err)...)
}

// applyWorkspace copies a server read-model into the model so state mirrors the
// server: id, name, slug, owner_org_id, bootstrap_blueprint_id, environment, region,
// lifecycle_state, default_registry_status, created_at, updated_at. Fields the
// read-model omits (an unset environment/region, or a blueprint-less workspace's
// bootstrap_blueprint_id) become null.
func applyWorkspace(m *workspaceModel, ws *client.Workspace) {
	m.ID = types.StringValue(ws.ID)
	m.Name = types.StringValue(ws.Name)
	m.Slug = types.StringValue(ws.Slug)
	m.OwnerOrgID = types.StringValue(ws.OwnerOrgID)
	m.BootstrapBlueprintID = stringOrNull(ws.BootstrapBlueprintID)
	m.Environment = stringOrNull(ws.Environment)
	m.Region = stringOrNull(ws.Region)
	m.LifecycleState = types.StringValue(ws.LifecycleState)
	m.DefaultRegistryStatus = types.StringValue(ws.DefaultRegistryStatus)
	m.CreatedAt = types.StringValue(ws.CreatedAt)
	m.UpdatedAt = types.StringValue(ws.UpdatedAt)
}

// stringOrNull maps an empty (omitted) read-model string to a null attribute and any
// other value to a known string, so an unset optional field round-trips as null.
func stringOrNull(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// isUUID reports whether s is a canonical 8-4-4-4-12 hex UUID — the bare-id import
// form. It reuses the compiled UUID pattern the installation resource defines (same
// UUID shape) rather than duplicating the regex.
func isUUID(s string) bool { return installationUUIDPattern.MatchString(s) }
