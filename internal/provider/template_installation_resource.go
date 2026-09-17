package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// templateInstallationResource implements merulan_template_installation: a
// single template-marketplace install expressed as portable OpenTofu config.
// It is an API client only — every read and write goes over HTTP via the
// configured *client.Client; the provider never touches Postgres and never
// deletes child rows.
type templateInstallationResource struct {
	client *client.Client
}

// Interface assertions: the resource is configurable (pulls the API client from
// provider data), importable (so the conflict diagnostic's "import the existing
// installation" advice is actionable), and a plan modifier (so it can surface a
// planned in-place upgrade and BLOCK an upgrade over drifted/stale state).
var (
	_ resource.Resource                = (*templateInstallationResource)(nil)
	_ resource.ResourceWithConfigure   = (*templateInstallationResource)(nil)
	_ resource.ResourceWithImportState = (*templateInstallationResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*templateInstallationResource)(nil)
)

// NewTemplateInstallationResource is the factory the provider registers.
func NewTemplateInstallationResource() resource.Resource {
	return &templateInstallationResource{}
}

// templateInstallationModel maps the resource schema to Go values.
type templateInstallationModel struct {
	TemplateKey          types.String `tfsdk:"template_key"`
	Version              types.String `tfsdk:"version"`
	Namespace            types.String `tfsdk:"namespace"`
	Bindings             types.Map    `tfsdk:"bindings"`
	WorkspaceID          types.String `tfsdk:"workspace_id"`
	ID                   types.String `tfsdk:"id"`
	SourceHash           types.String `tfsdk:"source_hash"`
	Status               types.String `tfsdk:"status"`
	CreatedResourceCount types.Int64  `tfsdk:"created_resource_count"`
	DriftStatus          types.String `tfsdk:"drift_status"`
	PlanHash             types.String `tfsdk:"plan_hash"`
}

func (r *templateInstallationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_template_installation"
}

func (r *templateInstallationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Merulan template-marketplace installation. Installing creates the " +
			"template's constructs (dashboards, workflows, agents, grouping axes) in a workspace " +
			"namespace; the provider is API-only and never deletes the installed child resources.",
		Attributes: map[string]schema.Attribute{
			"template_key": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Key of the template package to install (for example `relationship-pull-test`).",
			},
			"version": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Template version to install. When omitted the server resolves the " +
					"published default; the resolved version is recorded in state from install provenance.",
			},
			"namespace": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Namespace the installation is scoped to within the workspace. The triple " +
					"`(workspace, template_key, namespace)` is unique — a duplicate returns a typed conflict.",
			},
			"bindings": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Role/entity bindings the template requires (for example `targetable = \"account\"`).",
			},
			"workspace_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Workspace the installation targets. Falls back to the provider's " +
					"`default_workspace_id` when omitted. The server ultimately scopes by the token's auth context.",
			},
			// Computed read-back fields. UseStateForUnknown keeps a refresh stable:
			// an unchanged plan reuses the prior known value instead of going unknown.
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned installation id (uuid). Also the import id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"source_hash": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Hash of the frozen template source the installation was created from.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Installation status (pending|installing|installed|failed).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_resource_count": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of child resources the installation created.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"drift_status": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Drift status of the installation as of the last refresh, from the read-only " +
					"plan endpoint (one of clean, not_installed, binding_change, source_update_available, " +
					"local_drift, missing_resource, forked, candidate_only, unknown). A `local_drift` or " +
					"`missing_resource` status over a planned upgrade is blocked at plan time.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"plan_hash": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Deterministic plan fingerprint from the read-only plan endpoint as of the " +
					"last refresh. It is evidence, not authority: it authorizes no write on its own.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early
// call), so it returns quietly; a wrong type is a provider bug and is surfaced.
func (r *templateInstallationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// Create installs the template, then reads provenance so state matches the
// server exactly. A duplicate install (the (workspace, key, namespace) unique
// key already exists) surfaces an operator-actionable conflict diagnostic.
func (r *templateInstallationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var plan templateInstallationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	bindings, diags := bindingsToMap(ctx, plan.Bindings)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	result, err := r.client.InstallTemplate(ctx, client.InstallRequest{
		Operation:   "create",
		WorkspaceID: stringOrEmpty(plan.WorkspaceID),
		Key:         plan.TemplateKey.ValueString(),
		Version:     stringOrEmpty(plan.Version),
		Namespace:   stringOrEmpty(plan.Namespace),
		Bindings:    bindings,
	})
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindConflict {
			resp.Diagnostics.AddError(
				"Template already installed in this namespace",
				fmt.Sprintf(
					"A template installation already exists for key %q in namespace %q. The "+
						"(workspace, template_key, namespace) triple must be unique. Choose a "+
						"different namespace, or import the existing installation with "+
						"`terraform import merulan_template_installation.<name> <installation-id>` "+
						"and manage it from there.",
					plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace),
				),
			)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	// Seed computed fields from the install result up front so that even if the
	// follow-up provenance read fails the id is persisted and the installation
	// is not orphaned. The drift fields default to null (a known value) so even
	// the provenance-failure path below sets valid, unknown-free state; the
	// success path replaces them with the live drift from the plan endpoint.
	plan.ID = types.StringValue(result.InstallationID)
	plan.Status = types.StringValue(result.Status)
	plan.CreatedResourceCount = types.Int64Value(int64(result.CreatedResourceCount))
	if result.Namespace != "" {
		plan.Namespace = types.StringValue(result.Namespace)
	}
	plan.DriftStatus = types.StringNull()
	plan.PlanHash = types.StringNull()

	prov, err := r.client.GetProvenance(ctx, stringOrEmpty(plan.WorkspaceID), result.InstallationID)
	if err != nil {
		// The install succeeded; record what we have and surface the read failure.
		// A subsequent refresh reconciles source_hash/version/bindings + drift.
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	resp.Diagnostics.Append(applyProvenance(ctx, &plan, prov)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.augmentWithDrift(ctx, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read refreshes state from provenance. A 404 means the installation is gone
// server-side (drift): the resource is removed from state so a plan recreates
// it. Other errors surface as diagnostics.
func (r *templateInstallationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state templateInstallationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	prov, err := r.client.GetProvenance(ctx, stringOrEmpty(state.WorkspaceID), state.ID.ValueString())
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	resp.Diagnostics.Append(applyProvenance(ctx, &state, prov)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.augmentWithDrift(ctx, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ModifyPlan is the plan-time gate. It does two things and nothing destructive:
//
//   - When a NEW version (or new bindings) is planned over an existing install, it
//     recognizes the in-place upgrade and surfaces a clear plan-time message so the
//     operator sees an upgrade is being planned (the actual in-place apply is owned
//     by a later task, provider-version-update). It does not recreate the resource.
//   - Before allowing that upgrade, it re-runs the read-only plan endpoint for the
//     DESIRED install and BLOCKS with a typed requires_resolution / replan diagnostic
//     if the installed resources have drifted (local_drift / missing_resource) or the
//     plan is stale (recommendedAction = replan). An upgrade must never be applied
//     over drifted or stale state.
//
// On a create plan (no prior state) or a destroy plan (no proposed plan) it returns
// without blocking — there is nothing to upgrade over.
func (r *templateInstallationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Destroy: no proposed plan. Create: no prior state. Neither is an upgrade.
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	// Without a configured client the drift gate cannot run; the unconfigured-client
	// error surfaces in the apply phase. Do not block here on a provider config issue.
	if r.client == nil {
		return
	}

	var state, plan templateInstallationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !isUpgradePlanned(state, plan) {
		return
	}

	bindings, diags := bindingsToMap(ctx, plan.Bindings)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Re-classify the DESIRED install: this is the live drift the upgrade would
	// apply over. A plan failure here must fail closed — an upgrade may not proceed
	// when its safety cannot be established — so it surfaces as an error.
	desired, err := r.client.Plan(ctx, client.PlanRequest{
		WorkspaceID: stringOrEmpty(plan.WorkspaceID),
		Key:         plan.TemplateKey.ValueString(),
		Version:     stringOrEmpty(plan.Version),
		Namespace:   stringOrEmpty(plan.Namespace),
		Bindings:    bindings,
	})
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	if reason, blocked := upgradeBlockedBy(desired); blocked {
		resp.Diagnostics.AddError(
			"Template upgrade requires resolution (requires_resolution / replan)",
			fmt.Sprintf(
				"An in-place upgrade of %q in namespace %q was planned, but %s. The installed "+
					"resources have drifted or are stale, and an upgrade must not be applied over "+
					"drifted or stale state. Resolve the drift (reconcile or re-import the affected "+
					"resources in the Merulan application) or re-plan so the upgrade applies over a "+
					"clean, current installation, then re-run plan.",
				plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace), reason,
			),
		)
		return
	}

	// Clean install: allow the upgrade to proceed and name it at plan time.
	resp.Diagnostics.AddWarning(
		"In-place template upgrade planned",
		fmt.Sprintf(
			"An in-place upgrade of %q in namespace %q is planned (installed version %s → requested %s). "+
				"The installation is not drifted, so the upgrade will proceed to apply.",
			plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace),
			describeVersion(state.Version), describeVersion(plan.Version),
		),
	)
}

// Update maps a planned version/binding change to a Merulan in-place upgrade. It is
// preview-then-apply with a hard compare-and-set, and it never retries a write:
//
//   - It calls the read-shaped upgrade-preview for the DESIRED install. The preview
//     emits the stale-guard evidence (plan hash, install updated_at, source hash,
//     per-mutable-child tokens). Any disposition other than "apply" (blocked /
//     replan) is fatal BEFORE any write — the apply endpoint is never called.
//   - On an "apply" disposition it calls upgrade-apply, echoing the EXACT stale-guard
//     evidence the preview emitted. The deterministic Idempotency-Key is derived
//     inside the client; a transport failure is NOT auto-retried.
//   - On status "applied" it refreshes state from provenance (new version +
//     source_hash) exactly as Read does. On "stale_plan" / "replan" it surfaces a
//     typed RE-PLAN diagnostic and does NOT retry the write (the operator re-plans so
//     a fresh preview is taken). On "requires_resolution" it fails closed with no
//     mutation.
//
// Server-derived free text (preview blockers, apply reason) is token-scrubbed before
// it reaches a diagnostic.
func (r *templateInstallationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var state, plan templateInstallationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	bindings, diags := bindingsToMap(ctx, plan.Bindings)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Preview the upgrade. The preview is the sole source of the compare-and-set
	// evidence the apply must replay; the provider never fabricates it.
	preview, err := r.client.UpgradePreview(ctx, client.UpgradePreviewRequest{
		WorkspaceID:   stringOrEmpty(plan.WorkspaceID),
		Key:           plan.TemplateKey.ValueString(),
		TargetVersion: stringOrEmpty(plan.Version),
		Namespace:     stringOrEmpty(plan.Namespace),
		Bindings:      bindings,
	})
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	// Anything other than "apply" is fatal before any write: a drifted or stale
	// installation must be resolved or re-planned first. NO apply is attempted.
	if preview.Disposition != upgradeDispositionApply {
		summary, detail := r.upgradePreviewBlockedDiag(plan, preview)
		resp.Diagnostics.AddError(summary, detail)
		return
	}

	// Apply the upgrade, echoing the EXACT stale-guard evidence the preview emitted.
	applied, err := r.client.UpgradeApply(ctx, client.UpgradeApplyRequest{
		WorkspaceID:              stringOrEmpty(plan.WorkspaceID),
		Key:                      plan.TemplateKey.ValueString(),
		TargetVersion:            stringOrEmpty(plan.Version),
		Namespace:                stringOrEmpty(plan.Namespace),
		Bindings:                 bindings,
		ExpectedPlanHash:         preview.StaleGuard.ExpectedPlanHash,
		ExpectedInstallUpdatedAt: preview.StaleGuard.ExpectedInstallUpdatedAt,
		ExpectedSourceHash:       preview.StaleGuard.ExpectedSourceHash,
		ExpectedResourceTokens:   preview.StaleGuard.ExpectedResourceTokens,
	})
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	switch applied.Status {
	case upgradeStatusApplied:
		// fall through to the provenance refresh below.
	case upgradeStatusStalePlan, upgradeStatusReplan:
		// The preview evidence the apply replayed is stale: the install moved between
		// preview and apply. Surface a typed re-plan diagnostic and do NOT retry the
		// write — the operator re-plans so a fresh preview is taken.
		summary, detail := r.upgradeReplanDiag(plan, applied)
		resp.Diagnostics.AddError(summary, detail)
		return
	case upgradeStatusRequiresResolution:
		// The installation drifted; the apply made no mutation. Fail closed.
		summary, detail := r.upgradeRequiresResolutionDiag(plan, applied)
		resp.Diagnostics.AddError(summary, detail)
		return
	default:
		resp.Diagnostics.AddError(
			"Unexpected template upgrade status",
			r.client.Scrub(fmt.Sprintf(
				"The upgrade-apply for %q in namespace %q returned an unrecognized status %q (%s). "+
					"No state change was recorded. Re-run plan and retry.",
				plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace),
				applied.Status, reasonOr(applied.Reason, "no reason provided"),
			)),
		)
		return
	}

	// Applied: refresh state from provenance (new version + source_hash) exactly as
	// Read does, so state mirrors the upgraded installation.
	prov, err := r.client.GetProvenance(ctx, stringOrEmpty(plan.WorkspaceID), plan.ID.ValueString())
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	resp.Diagnostics.Append(applyProvenance(ctx, &plan, prov)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.augmentWithDrift(ctx, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete is intentionally unsupported: the provider is API-only and must NEVER
// delete template-installed child rows. Removal happens in the Merulan app.
// Returning an error leaves the resource in state (it is not deleted), and no
// destructive API is called.
func (r *templateInstallationResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError(
		"Deleting a Merulan template installation through OpenTofu is not supported",
		"This provider is API-only and never deletes the child resources a template install "+
			"created. Remove a template installation in the Merulan application. To stop managing "+
			"it with OpenTofu without deleting anything server-side, run "+
			"`terraform state rm merulan_template_installation.<name>`.",
	)
}

// ImportState adopts an existing installation into OpenTofu state. It accepts
// BOTH import-id forms from PREREQUISITE-CONTRACT §"Import id" and normalizes
// either to the canonical installation UUID; Read then populates the rest of
// state from provenance, so both forms refresh to identical state:
//
//   - the bare installation UUID — used directly, scoped to the provider's default
//     workspace (the UUID form carries no workspace);
//   - the `workspace_id/template_key/namespace` alt form (three non-empty,
//     slash-separated segments) — the workspace segment is AUTHORITATIVE: it scopes
//     the ListInstalled lookup so the alt form can only resolve an installation in
//     THAT workspace (audit finding #8 — the old lookup ignored the segment and
//     could resolve a same-(key,namespace) install in a different workspace), it is
//     stamped into state so the follow-up Read refreshes the same workspace, and an
//     import the configured token cannot serve (a fixed-token workspace conflict) is
//     REJECTED before the lookup runs.
//
// Import is PROVENANCE-FIRST: only a provenance-backed install can be adopted.
// A resolved/UUID id with NO provenance is a no-provenance CANDIDATE — it is
// REJECTED with an operator-actionable diagnostic rather than letting Read
// silently remove the resource and leave empty state. Candidates require
// explicit operator adoption in the Merulan application, not import.
func (r *templateInstallationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	resolvedID, importWorkspace, ok := r.resolveImportID(ctx, strings.TrimSpace(req.ID), resp)
	if !ok {
		return
	}

	// PROVENANCE-FIRST gate, scoped to the import workspace (the alt form's segment,
	// else the provider default). A 404 means the id is not a managed installation in
	// that workspace (a candidate, or a sibling-workspace id the workspace-scoped
	// read does not see); fail loudly with adoption guidance instead of letting Read
	// remove the resource and create empty state. Other errors surface as-is.
	if _, err := r.client.GetProvenance(ctx, importWorkspace, resolvedID); err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			resp.Diagnostics.AddError(
				"Import id is not a managed template installation",
				fmt.Sprintf(
					"No template-install provenance was found for id %q, so it is not a managed "+
						"installation. Only provenance-backed installs can be imported. A live "+
						"resource without install provenance is a candidate and requires explicit "+
						"operator adoption in the Merulan application before it can be managed with "+
						"OpenTofu — it cannot be imported directly.",
					resolvedID,
				),
			)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}

	// Stamp the canonical id; Read populates the remaining state. The alt form also
	// stamps its authoritative workspace so the follow-up Read refreshes that same
	// workspace (the UUID form leaves workspace_id null → the provider default).
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), resolvedID)...)
	if importWorkspace != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), importWorkspace)...)
	}
}

// resolveImportID normalizes an import id into the canonical installation UUID and
// the workspace the import is scoped to. A bare UUID is returned unchanged with an
// empty workspace (⇒ the provider default). The `workspace_id/template_key/namespace`
// alt form is resolved against ListInstalled SCOPED TO its workspace segment,
// matching (template_key, namespace) within that workspace; its workspace is returned
// so it can be stamped into state. A workspace the token cannot serve is rejected
// BEFORE ListInstalled runs. Any other shape — or an alt form that matches no
// installed row — adds an operator-actionable diagnostic and returns ok=false.
func (r *templateInstallationResource) resolveImportID(ctx context.Context, id string, resp *resource.ImportStateResponse) (string, string, bool) {
	if isInstallationUUID(id) {
		return id, "", true
	}

	segments := strings.Split(id, "/")
	if len(segments) != 3 || segments[0] == "" || segments[1] == "" || segments[2] == "" {
		resp.Diagnostics.AddError(
			"Unrecognized template installation import id",
			fmt.Sprintf(
				"The import id %q is neither an installation id (uuid) nor the "+
					"`workspace_id/template_key/namespace` alt form (three non-empty, "+
					"slash-separated segments). Import by the installation id from the install "+
					"output, or by `<workspace_id>/<template_key>/<namespace>`.",
				id,
			),
		)
		return "", "", false
	}
	workspaceID, templateKey, namespace := segments[0], segments[1], segments[2]

	// Reject a wrong-workspace import BEFORE the lookup: if the configured token is
	// bound to a different workspace the server would ignore the alt form's workspace
	// and could resolve/import an install from the token's workspace instead.
	if err := r.client.EnsureWorkspaceServable(workspaceID); err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return "", "", false
	}

	// Scope the installed-list lookup to the alt form's workspace so it cannot match a
	// same-(key,namespace) install in a DIFFERENT workspace (audit finding #8).
	installed, err := r.client.ListInstalled(ctx, workspaceID)
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return "", "", false
	}
	for _, item := range installed.Items {
		if item.TemplateKey == templateKey && item.Namespace == namespace {
			return item.ID, workspaceID, true
		}
	}

	resp.Diagnostics.AddError(
		"No provenanced installation matches the import id",
		fmt.Sprintf(
			"No provenanced installation found for %s/%s in workspace %s — only "+
				"provenance-backed installs can be imported. Confirm the template key and "+
				"namespace, or import by the installation id instead.",
			templateKey, namespace, workspaceID,
		),
	)
	return "", "", false
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

const (
	unconfiguredSummary = "Merulan API client not configured"
	unconfiguredDetail  = "The provider was not configured with a usable Merulan API client. " +
		"Set the provider's base_url/token (or the MERULAN_* environment variables)."
)

// installationUUIDPattern matches the canonical installation-id import form: a
// hyphenated 8-4-4-4-12 hex UUID, the same shape z.string().uuid() pins on the
// server (PREREQUISITE-CONTRACT §"Import id"). Validating shape locally lets
// ImportState tell the UUID form from the slash-separated alt form without a new
// dependency.
var installationUUIDPattern = regexp.MustCompile(
	`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`,
)

// isInstallationUUID reports whether s is a bare installation UUID (and so can
// be used directly as the import id without an alt-form lookup).
func isInstallationUUID(s string) bool {
	return installationUUIDPattern.MatchString(s)
}

// applyProvenance copies a provenance read into the model so state mirrors the
// server: id, template_key, version, namespace, bindings, source_hash, status,
// and the created-resource count.
func applyProvenance(ctx context.Context, m *templateInstallationModel, prov *client.Provenance) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(prov.ID)
	m.TemplateKey = types.StringValue(prov.TemplateKey)
	m.Version = types.StringValue(prov.TemplateVersion)
	m.Namespace = types.StringValue(prov.Namespace)
	m.SourceHash = types.StringValue(prov.SourceHash)
	m.Status = types.StringValue(prov.Status)
	m.CreatedResourceCount = types.Int64Value(int64(len(prov.CreatedResources)))

	bindings, d := types.MapValueFrom(ctx, types.StringType, prov.Bindings)
	diags.Append(d...)
	m.Bindings = bindings
	return diags
}

// bindingsToMap converts the schema's Map attribute into a plain map for the
// install request. A null/unknown map yields a nil map (no bindings sent).
func bindingsToMap(ctx context.Context, m types.Map) (map[string]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if m.IsNull() || m.IsUnknown() {
		return nil, diags
	}
	out := make(map[string]string, len(m.Elements()))
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	return out, diags
}

// stringOrEmpty returns the string value, treating null/unknown as empty.
func stringOrEmpty(v types.String) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return v.ValueString()
}

// describeVersion renders a version for an operator message, naming an omitted
// (server-resolved) version explicitly rather than printing an empty string.
func describeVersion(v types.String) string {
	if s := stringOrEmpty(v); s != "" {
		return s
	}
	return "(server default)"
}

// mutableResourceKinds are the created child kinds whose live row carries a
// compare-and-set token an upgrade apply re-checks (PREREQUISITE-CONTRACT §2). Drift
// of one of these blocks an upgrade; every other created kind is evidence-only.
var mutableResourceKinds = map[string]struct{}{
	"dashboard":         {},
	"workflow_template": {},
}

// blockingDriftStatuses are the drift categories that make an installation unsafe to
// upgrade in place: a live child edited after install (local_drift) or a child that
// was deleted (missing_resource). Both demand operator resolution before an upgrade.
func isBlockingDriftStatus(status string) bool {
	return status == "local_drift" || status == "missing_resource"
}

// augmentWithDrift populates the computed drift_status + plan_hash from the read-only
// plan endpoint for the resource's installed key/version/namespace/bindings. Drift is
// an ADDITIVE augmentation of the provenance refresh: the base read already
// succeeded, so a plan-endpoint failure is surfaced as a WARNING and the two fields
// are set to null (a known value) rather than failing the whole refresh.
func (r *templateInstallationResource) augmentWithDrift(ctx context.Context, m *templateInstallationModel, diags *diag.Diagnostics) {
	bindings, bdiags := bindingsToMap(ctx, m.Bindings)
	diags.Append(bdiags...)
	if diags.HasError() {
		return
	}

	plan, err := r.client.Plan(ctx, client.PlanRequest{
		WorkspaceID: stringOrEmpty(m.WorkspaceID),
		Key:         m.TemplateKey.ValueString(),
		Version:     stringOrEmpty(m.Version),
		Namespace:   stringOrEmpty(m.Namespace),
		Bindings:    bindings,
	})
	if err != nil {
		diags.Append(r.client.WarningDiagnostics(err)...)
		m.DriftStatus = types.StringNull()
		m.PlanHash = types.StringNull()
		return
	}
	m.DriftStatus = types.StringValue(plan.Status)
	m.PlanHash = types.StringValue(plan.PlanHash)
}

// isUpgradePlanned reports whether the proposed plan is an in-place upgrade of an
// existing install: an explicit version change, or a binding change. An omitted
// (null/unknown) planned version is NOT treated as a change — the server resolves it.
func isUpgradePlanned(state, plan templateInstallationModel) bool {
	if !plan.Version.IsNull() && !plan.Version.IsUnknown() &&
		plan.Version.ValueString() != state.Version.ValueString() {
		return true
	}
	if !plan.Bindings.IsUnknown() && !plan.Bindings.Equal(state.Bindings) {
		return true
	}
	return false
}

// Upgrade preview dispositions and apply terminals (PREREQUISITE-CONTRACT §"Merulan
// endpoints"). Only an "apply" disposition authorizes a write, and only an "applied"
// terminal advances the installation.
const (
	upgradeDispositionApply = "apply"

	upgradeStatusApplied            = "applied"
	upgradeStatusStalePlan          = "stale_plan"
	upgradeStatusReplan             = "replan"
	upgradeStatusRequiresResolution = "requires_resolution"
)

// upgradePreviewBlockedDiag builds the typed diagnostic for a preview that did NOT
// disposition "apply". A "replan" preview is stale (re-plan); any other non-apply
// disposition is a drift/requirements block (requires_resolution). In both cases no
// write was attempted. The detail names the disposition + the operator-facing
// blockers, token-scrubbed.
func (r *templateInstallationResource) upgradePreviewBlockedDiag(plan templateInstallationModel, preview *client.UpgradePreview) (string, string) {
	reason := describeBlockers(preview.Blockers)
	if reason == "" {
		reason = reasonOr(preview.Plan.Status, "the installation is not in a state that can be upgraded")
	}
	if preview.Disposition == upgradeStatusReplan {
		detail := fmt.Sprintf(
			"An in-place upgrade of %q in namespace %q to %s cannot be applied: the upgrade preview "+
				"returned disposition \"replan\" (%s). The recorded plan is stale or incomplete and no "+
				"write was attempted. Re-run plan so a fresh upgrade preview is taken, then apply.",
			plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace), describeVersion(plan.Version), reason,
		)
		return "Template upgrade must be re-planned (replan)", r.client.Scrub(detail)
	}
	detail := fmt.Sprintf(
		"An in-place upgrade of %q in namespace %q to %s cannot be applied: the upgrade preview "+
			"returned disposition %q (requires_resolution — %s). An upgrade is never applied over a "+
			"drifted or stale installation, so no write was attempted. Resolve the drift (reconcile or "+
			"re-import the affected resources in the Merulan application) or re-plan, then re-run plan.",
		plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace), describeVersion(plan.Version),
		preview.Disposition, reason,
	)
	return "Template upgrade requires resolution (requires_resolution)", r.client.Scrub(detail)
}

// upgradeReplanDiag builds the typed RE-PLAN diagnostic for a "stale_plan" / "replan"
// apply terminal: the compare-and-set evidence the apply replayed was stale, so the
// write was rejected and is NOT retried.
func (r *templateInstallationResource) upgradeReplanDiag(plan templateInstallationModel, applied *client.UpgradeApply) (string, string) {
	detail := fmt.Sprintf(
		"The in-place upgrade of %q in namespace %q could not be applied: the apply returned %q "+
			"because the installation moved between preview and apply (the compare-and-set evidence is "+
			"stale — %s). No write was retried. Re-run plan so a fresh upgrade preview is taken, then apply.",
		plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace),
		applied.Status, reasonOr(applied.Reason, "stale plan evidence"),
	)
	return "Template upgrade must be re-planned (stale plan)", r.client.Scrub(detail + upgradeEvidenceSuffix(applied))
}

// upgradeRequiresResolutionDiag builds the typed diagnostic for a
// "requires_resolution" apply terminal: the installation drifted and the apply made
// NO mutation. The server's resolution causes + per-resource outcomes are surfaced so
// an operator sees exactly WHY the apply refused and that nothing was mutated.
func (r *templateInstallationResource) upgradeRequiresResolutionDiag(plan templateInstallationModel, applied *client.UpgradeApply) (string, string) {
	detail := fmt.Sprintf(
		"The in-place upgrade of %q in namespace %q was not applied: the apply returned "+
			"requires_resolution (%s). The installation drifted and the apply made no mutation. Resolve "+
			"the drift in the Merulan application, then re-run plan.",
		plan.TemplateKey.ValueString(), stringOrEmpty(plan.Namespace),
		reasonOr(applied.Reason, "the installation requires resolution before it can be upgraded"),
	)
	return "Template upgrade requires resolution", r.client.Scrub(detail + upgradeEvidenceSuffix(applied))
}

// upgradeEvidenceSuffix appends the apply's STRING-enum resolution causes and the
// per-resource outcomes to an operator diagnostic, so a refused apply reports WHY it
// could not proceed and that nothing was mutated. It returns "" when neither is
// present (e.g. a stale_plan terminal carries no resolutions).
func upgradeEvidenceSuffix(applied *client.UpgradeApply) string {
	var b strings.Builder
	if res := strings.Join(applied.Resolutions, ", "); res != "" {
		fmt.Fprintf(&b, " Resolutions required: %s.", res)
	}
	if out := describeResourceOutcomes(applied.Resources); out != "" {
		fmt.Fprintf(&b, " Resource outcomes: %s.", out)
	}
	return b.String()
}

// describeResourceOutcomes renders the apply's per-resource outcomes into a compact
// operator string ("dashboard d-1: unchanged; workflow_template w-1: restamped"). It
// returns "" when no resource carries an outcome.
func describeResourceOutcomes(resources []client.UpgradeApplyResource) string {
	parts := make([]string, 0, len(resources))
	for _, res := range resources {
		if res.Outcome == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %s: %s", res.ResourceType, res.ResourceID, res.Outcome))
	}
	return strings.Join(parts, "; ")
}

// describeBlockers renders the preview's STRING-enum blockers into a compact operator
// string ("local_drift; required_binding_missing"). It returns "" when there are
// none. The server reports blockers as enum codes, not objects.
func describeBlockers(blockers []string) string {
	return strings.Join(blockers, "; ")
}

// reasonOr returns reason when it carries non-whitespace text, else fallback.
func reasonOr(reason, fallback string) string {
	if strings.TrimSpace(reason) != "" {
		return reason
	}
	return fallback
}

// upgradeBlockedBy decides whether the desired plan is unsafe to upgrade over and, if
// so, returns an operator-facing reason. It blocks when the overall status is a
// blocking drift, when any mutable child's evidence shows blocking drift, or when the
// recommended action is replan (the plan is stale/incomplete).
func upgradeBlockedBy(plan *client.Plan) (string, bool) {
	if plan.RecommendedAction == "replan" {
		return "the plan is stale or incomplete (recommended action: replan)", true
	}
	if isBlockingDriftStatus(plan.Status) {
		return fmt.Sprintf("the installation has drifted (status: %s)", plan.Status), true
	}
	for _, e := range plan.Evidence {
		if _, mutable := mutableResourceKinds[e.ResourceType]; mutable && isBlockingDriftStatus(e.Status) {
			return fmt.Sprintf("a managed %s (%s) has drifted (status: %s)", e.ResourceType, e.ResourceID, e.Status), true
		}
	}
	return "", false
}
