package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// operatorOverrideResource implements the four operator-override resources —
// merulan_dashboard_override, merulan_workflow_override, merulan_agent_override, and
// merulan_ontology_field_override. All four manage the SAME OperatorOverride read-model:
// one operator-owned patch over a package-installed child. They differ ONLY by the
// hardcoded resourceType (dashboard | workflow | agent | ontology_field) they target.
// Rather than four divergent per-kind copies (a smell), one struct is parameterized by
// resourceType — the kind is config, not branched code (mirrors the
// config_descriptor_data_source.go three-descriptor pattern). Like every part of the
// provider it is an API client only: create/read/update/delete/import all go over HTTP
// via the configured *client.Client, never Postgres. An override carries NO secret —
// only ids, a scope, a reason, and the operator's typed patch.
type operatorOverrideResource struct {
	client *client.Client
	// resourceType is BOTH the metadata suffix (merulan_<resourceType>_override) and the
	// override's resourceType discriminator sent on every upsert. The class hardcodes it;
	// the server enforces it. One field drives both axes, keeping the four resources a
	// single code path.
	resourceType string
}

// Interface assertions: the resource is configurable (pulls the API client from provider
// data) and importable (by override id OR installation_id/resource_type/construct_key
// composite). It has a real in-place Update (re-post upsert) and a real Delete (server
// removal), so it is NOT a plan modifier.
var (
	_ resource.Resource                = (*operatorOverrideResource)(nil)
	_ resource.ResourceWithConfigure   = (*operatorOverrideResource)(nil)
	_ resource.ResourceWithImportState = (*operatorOverrideResource)(nil)
)

// NewDashboardOverrideResource is the factory for merulan_dashboard_override.
func NewDashboardOverrideResource() resource.Resource {
	return &operatorOverrideResource{resourceType: "dashboard"}
}

// NewWorkflowOverrideResource is the factory for merulan_workflow_override.
func NewWorkflowOverrideResource() resource.Resource {
	return &operatorOverrideResource{resourceType: "workflow"}
}

// NewAgentOverrideResource is the factory for merulan_agent_override.
func NewAgentOverrideResource() resource.Resource {
	return &operatorOverrideResource{resourceType: "agent"}
}

// NewOntologyFieldOverrideResource is the factory for merulan_ontology_field_override.
func NewOntologyFieldOverrideResource() resource.Resource {
	return &operatorOverrideResource{resourceType: "ontology_field"}
}

// operatorOverrideModel maps the resource schema to Go values. The inputs are the upsert
// contract (installation_id / construct_key / resolved_resource_id / scope /
// owner_member_id / reason / patch / expected_revision); the computed fields are server
// read-back (id, resource_type, revision, timestamps). No field is a secret.
type operatorOverrideModel struct {
	InstallationID     types.String `tfsdk:"installation_id"`
	ConstructKey       types.String `tfsdk:"construct_key"`
	ResolvedResourceID types.String `tfsdk:"resolved_resource_id"`
	Scope              types.String `tfsdk:"scope"`
	OwnerMemberID      types.String `tfsdk:"owner_member_id"`
	Reason             types.String `tfsdk:"reason"`
	Patch              types.Map    `tfsdk:"patch"`
	ExpectedRevision   types.Int64  `tfsdk:"expected_revision"`

	ID           types.String `tfsdk:"id"`
	ResourceType types.String `tfsdk:"resource_type"`
	Revision     types.Int64  `tfsdk:"revision"`
	CreatedAt    types.String `tfsdk:"created_at"`
	UpdatedAt    types.String `tfsdk:"updated_at"`
}

func (r *operatorOverrideResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.resourceType + "_override"
}

func (r *operatorOverrideResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: fmt.Sprintf(
			"Manage an operator-owned override patch over a package-installed %s child. The provider is "+
				"API-only: it upserts, reads, and removes the override over HTTP and never writes to Postgres. "+
				"An override CANNOT mutate server-authoritative package fields (source hash, version, template "+
				"key, construct key, package-owned handler / Function-Action runtime ids) — the provider refuses "+
				"such a patch before any server call. The patch carries an expected_revision for optimistic "+
				"concurrency: a stale revision fails closed with a typed 409. The override stores NO secret.",
			r.resourceType,
		),
		Attributes: map[string]schema.Attribute{
			"installation_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Id of the template installation whose child this override patches.",
			},
			"construct_key": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Construct key of the package-installed child being overridden.",
			},
			"resolved_resource_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Resolved id of the concrete child resource the override targets.",
			},
			"scope": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Override scope (the boundary the operator claims ownership at).",
			},
			"owner_member_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Member id of the operator who owns this override.",
			},
			"reason": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Operator-supplied reason the override exists (audit context).",
			},
			"patch": schema.MapAttribute{
				Required:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Typed override patch (string→string). It may NOT carry a server-authoritative " +
					"immutable field (source_hash / version / template_key / construct_key, in snake or camel case, " +
					"or any package-owned handler / runtime id key) — such a patch is rejected before any server call.",
			},
			"expected_revision": schema.Int64Attribute{
				Optional: true,
				MarkdownDescription: "Optimistic-concurrency token: the override revision the operator expects. When " +
					"set, a server-side mismatch fails closed with a typed 409 instead of overwriting a " +
					"concurrently-bumped override. Omit for an unconditional upsert.",
			},
			// Computed read-back fields. UseStateForUnknown keeps a refresh stable: an
			// unchanged plan reuses the prior known value instead of going unknown.
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned override id (uuid). Also the resource's tracking and import id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"resource_type": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Override target kind — always this resource's class " +
					"(dashboard / workflow / agent / ontology_field).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"revision": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Server optimistic revision, bumped on every upsert of the same override.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the override was created.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp the override was last upserted server-side.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early call),
// so it returns quietly; a wrong type is a provider bug and is surfaced.
func (r *operatorOverrideResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// Create upserts the override and maps the server read-model back into state. The
// immutable-key guard runs FIRST: a patch carrying a server-authoritative field is
// rejected with a clean diagnostic before any server call (spec: "provider refuses to
// mutate ...").
func (r *operatorOverrideResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan operatorOverrideModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	r.upsert(ctx, &plan, &resp.Diagnostics, &resp.State)
}

// Read refreshes state from the server read-model, looking the override up by its id. A
// 404 means the override is gone server-side: the resource is removed from state so a
// plan recreates it. Other errors surface as diagnostics.
func (r *operatorOverrideResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state operatorOverrideModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	override, err := r.client.GetOperatorOverride(ctx, state.ID.ValueString(), "")
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	resp.Diagnostics.Append(applyOverride(ctx, &state, override)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update re-posts the override: the server upserts on (installation, resourceType,
// constructKey), so an in-place change is the same idempotent write as Create — the
// immutable-key guard runs first and the configured expected_revision drives the
// server-side compare-and-set.
func (r *operatorOverrideResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan operatorOverrideModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	r.upsert(ctx, &plan, &resp.Diagnostics, &resp.State)
}

// Delete really removes the override server-side (unlike the typed-unsupported Delete on
// workspace/binding). It passes the state's expected_revision so a stale token fails
// closed with a typed 409 rather than deleting an override another writer bumped.
func (r *operatorOverrideResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state operatorOverrideModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteOperatorOverride(ctx, state.ID.ValueString(), optionalInt(state.ExpectedRevision), ""); err != nil {
		r.appendWriteDiag(err, &resp.Diagnostics)
	}
}

// ImportState adopts an existing override into OpenTofu state. It accepts BOTH import-id
// forms and resolves either to the canonical override; Read then populates the rest of
// state from the server read-model:
//
//   - the bare override UUID — validated via GetOperatorOverride (a 404 rejects the
//     import loudly rather than letting Read silently remove the resource);
//   - the `installation_id/resource_type/construct_key` composite (three non-empty,
//     slash-separated segments) — resolved via ResolveOperatorOverride.
//
// A composite whose resource_type segment, or a fetched override whose resourceType, does
// not match this resource's class is rejected: importing a dashboard override through
// merulan_workflow_override is an operator error, not a silent type-confusion.
func (r *operatorOverrideResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	id := strings.TrimSpace(req.ID)

	var override *client.OperatorOverride
	if isUUID(id) {
		fetched, err := r.client.GetOperatorOverride(ctx, id, "")
		if err != nil {
			r.appendImportLookupDiag(id, err, resp)
			return
		}
		override = fetched
	} else {
		segments := strings.Split(id, "/")
		if len(segments) != 3 || segments[0] == "" || segments[1] == "" || segments[2] == "" {
			resp.Diagnostics.AddError(
				"Unrecognized override import id",
				fmt.Sprintf(
					"The import id %q is neither an override id (uuid) nor the "+
						"`installation_id/resource_type/construct_key` composite (three non-empty, "+
						"slash-separated segments). Import by the override id, or by "+
						"`<installation_id>/<resource_type>/<construct_key>`.",
					id,
				),
			)
			return
		}
		if segments[1] != r.resourceType {
			resp.Diagnostics.AddError(
				"Override import resource_type mismatch",
				fmt.Sprintf(
					"merulan_%s_override imports a %q override, but the composite import id %q names "+
						"resource_type %q. Use the merulan_%s_override resource to import that override.",
					r.resourceType, r.resourceType, id, segments[1], segments[1],
				),
			)
			return
		}
		fetched, err := r.client.ResolveOperatorOverride(ctx, segments[0], segments[1], segments[2], "")
		if err != nil {
			r.appendImportLookupDiag(id, err, resp)
			return
		}
		override = fetched
	}

	if override.ResourceType != r.resourceType {
		resp.Diagnostics.AddError(
			"Override import resource_type mismatch",
			fmt.Sprintf(
				"merulan_%s_override imports a %q override, but import id %q resolved to a %q override. "+
					"Use the merulan_%s_override resource to import that override.",
				r.resourceType, r.resourceType, id, override.ResourceType, override.ResourceType,
			),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), override.ID)...)
}

// upsert builds the upsert request from the plan, runs the immutable-key guard, posts it,
// and writes the server read-model into state. It is the shared body of Create and Update
// — both are the same idempotent (installation, resourceType, constructKey) upsert with
// the same provider-side immutable guard.
func (r *operatorOverrideResource) upsert(ctx context.Context, plan *operatorOverrideModel, diags *diag.Diagnostics, state *tfsdk.State) {
	patch, d := overridePatchToMap(ctx, plan.Patch)
	diags.Append(d...)
	if diags.HasError() {
		return
	}

	// Provider-side immutable guard: refuse a patch that targets a server-authoritative
	// package field BEFORE any server call. The server also rejects, but the provider
	// refuses first (spec 03: an override cannot mutate package source hash / version /
	// template key / construct key / package-owned handler / Function-Action runtime ids).
	if key, ok := firstImmutablePatchKey(patch); ok {
		diags.AddError(
			"Override patch targets an immutable package field",
			fmt.Sprintf(
				"The patch key %q is a server-authoritative package field an operator override may NOT mutate "+
					"(package source hash, version, template key, construct key, or a package-owned "+
					"handler / Function-Action runtime id). The provider refused the override before contacting "+
					"the server; nothing changed. Remove that key from the patch.",
				key,
			),
		)
		return
	}

	override, err := r.client.UpsertOperatorOverride(ctx, client.UpsertOperatorOverrideRequest{
		InstallationID:     plan.InstallationID.ValueString(),
		ResourceType:       r.resourceType,
		ConstructKey:       plan.ConstructKey.ValueString(),
		ResolvedResourceID: plan.ResolvedResourceID.ValueString(),
		Scope:              plan.Scope.ValueString(),
		OwnerMemberID:      plan.OwnerMemberID.ValueString(),
		Reason:             plan.Reason.ValueString(),
		Patch:              patch,
		ExpectedRevision:   optionalInt(plan.ExpectedRevision),
	}, "")
	if err != nil {
		r.appendWriteDiag(err, diags)
		return
	}

	diags.Append(applyOverride(ctx, plan, override)...)
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, plan)...)
}

// appendWriteDiag renders an upsert/delete failure. A 409 conflict is the stale-revision
// case — the expected_revision did not match the current server revision — and gets an
// operator-actionable, fail-closed message; anything else surfaces as the client
// diagnostic.
func (r *operatorOverrideResource) appendWriteDiag(err error, diags *diag.Diagnostics) {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Kind == client.KindConflict {
		diags.AddError(
			"Operator override revision is stale",
			"The Merulan API rejected this override write because the expected_revision did not match the "+
				"current server revision (HTTP 409). The write was refused and nothing changed (fail closed). "+
				"Refresh state (terraform plan / refresh) to pick up the current revision, then re-apply.",
		)
		return
	}
	diags.Append(r.client.Diagnostics(err)...)
}

// appendImportLookupDiag renders an import lookup failure. A not-found is the common case
// — the id/composite does not resolve to an override the token can serve — and gets an
// operator-actionable message; anything else surfaces as the client diagnostic.
func (r *operatorOverrideResource) appendImportLookupDiag(importID string, err error, resp *resource.ImportStateResponse) {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
		resp.Diagnostics.AddError(
			"No override matches the import id",
			fmt.Sprintf(
				"No %s override was found for import id %q. Confirm the override id, or the "+
					"`installation_id/resource_type/construct_key` composite, and that the configured token can "+
					"serve that override's workspace.",
				r.resourceType, importID,
			),
		)
		return
	}
	resp.Diagnostics.Append(r.client.Diagnostics(err)...)
}

// immutablePatchNeedles are the lowercase substrings a patch key may NOT contain: the
// server-authoritative package fields (in both snake_case and camelCase spellings) plus
// the package-owned handler / runtime id markers. A key is rejected if its lowercased
// form CONTAINS any needle, so `sourceHash`, `source_hash`, `packageVersion`,
// `blockHandlerId`, and `functionRuntimeId` are all caught regardless of spelling.
var immutablePatchNeedles = []string{
	"source_hash", "sourcehash",
	"version",
	"template_key", "templatekey",
	"construct_key", "constructkey",
	"handler",
	"runtime",
}

// firstImmutablePatchKey returns the first patch key that targets an immutable
// server-authoritative package field (case-insensitive substring match against
// immutablePatchNeedles), or ("", false) when the patch is clean.
func firstImmutablePatchKey(patch map[string]string) (string, bool) {
	for key := range patch {
		lower := strings.ToLower(key)
		for _, needle := range immutablePatchNeedles {
			if strings.Contains(lower, needle) {
				return key, true
			}
		}
	}
	return "", false
}

// overridePatchToMap converts the schema's Required Map attribute into a plain
// string→string map for the upsert request. A null/unknown map yields an empty map.
func overridePatchToMap(ctx context.Context, m types.Map) (map[string]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := make(map[string]string, len(m.Elements()))
	if m.IsNull() || m.IsUnknown() {
		return out, diags
	}
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	return out, diags
}

// optionalInt maps an Int64 attribute to a *int for the wire: a null/unknown value yields
// nil (the field is omitted) and any known value yields its int. It is how the optional
// expected_revision optimistic-concurrency token round-trips.
func optionalInt(v types.Int64) *int {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	i := int(v.ValueInt64())
	return &i
}

// applyOverride copies a server read-model into the model so state mirrors the server:
// every input echoes the server's stored value and the computed fields (id, resource_type,
// revision, timestamps) are filled. expected_revision is an operator input the server does
// NOT echo, so it is left as the plan/state carried it.
func applyOverride(ctx context.Context, m *operatorOverrideModel, o *client.OperatorOverride) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(o.ID)
	m.InstallationID = types.StringValue(o.InstallationID)
	m.ResourceType = types.StringValue(o.ResourceType)
	m.ConstructKey = types.StringValue(o.ConstructKey)
	m.ResolvedResourceID = types.StringValue(o.ResolvedResourceID)
	m.Scope = types.StringValue(o.Scope)
	m.OwnerMemberID = types.StringValue(o.OwnerMemberID)
	m.Reason = types.StringValue(o.Reason)

	patch, d := types.MapValueFrom(ctx, types.StringType, o.Patch)
	diags.Append(d...)
	m.Patch = patch

	m.Revision = types.Int64Value(int64(o.Revision))
	m.CreatedAt = types.StringValue(o.CreatedAt)
	m.UpdatedAt = types.StringValue(o.UpdatedAt)
	return diags
}
