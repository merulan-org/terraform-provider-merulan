package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// merulan_quality_resource is one authored Quality & Measurement configuration
// resource — a Metric Definition, Objective, Constraint, Constraint Group or
// notification binding — reconciled through the one configuration authority.
//
// The provider holds no model and no verdict. `body` is the resource body as
// JSON and is parsed by the authority for the declared kind, so HCL never
// becomes a second hand-written model of five schemas. Every change is planned
// by quality.configuration.plan and committed by quality.configuration.apply,
// so the answer an author is shown is the one that commits. The TypeScript
// projection of the same resource is src/resources/quality.ts.
type qualityResource struct{ client *client.Client }

var _ resource.Resource = (*qualityResource)(nil)
var _ resource.ResourceWithConfigure = (*qualityResource)(nil)
var _ resource.ResourceWithImportState = (*qualityResource)(nil)

func NewQualityResource() resource.Resource {
	return &qualityResource{}
}

type qualityResourceModel struct {
	Kind          types.String `tfsdk:"kind"`
	ResourceID    types.String `tfsdk:"resource_id"`
	DisplayName   types.String `tfsdk:"display_name"`
	Body          types.String `tfsdk:"body"`
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	Revision      types.Int64  `tfsdk:"revision"`
	Lifecycle     types.String `tfsdk:"lifecycle_state"`
	ContentDigest types.String `tfsdk:"content_digest"`
}

// qualityAuthorityOwnedKeys are the fields the authority stamps onto a stored
// resource on top of the author's body. The set is the authority's own inverse:
// deactivateQualityConfiguration strips exactly these to recover a body
// so a deactivation round-trip does not add authority-owned metadata to the body.
var qualityAuthorityOwnedKeys = map[string]struct{}{
	"id":          {},
	"revision":    {},
	"workspaceId": {},
	"displayName": {},
	"provenance":  {},
}

func (r *qualityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_quality_resource"
}

func (r *qualityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	identity := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "One authored Quality & Measurement configuration resource. Every change is planned and committed by the " +
			"configuration authority, fenced on the revision in state; destroy writes an inactive successor, so every retained " +
			"Constraint Run stays explainable.",
		Attributes: map[string]schema.Attribute{
			"kind":         schema.StringAttribute{Required: true, PlanModifiers: identity, MarkdownDescription: "The configuration kind the authority is versioned on."},
			"resource_id":  schema.StringAttribute{Required: true, PlanModifiers: identity},
			"display_name": schema.StringAttribute{Required: true},
			"body": schema.StringAttribute{Required: true, MarkdownDescription: "The resource body as a JSON object (write it with `jsonencode`). " +
				"Parsed by the configuration authority for the declared kind; the provider holds no field list of its own."},
			"workspace_id": schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{
				stringplanmodifier.UseStateForUnknown(),
				stringplanmodifier.RequiresReplace(),
			}},
			"revision": schema.Int64Attribute{Computed: true},
			// Not `lifecycle`: that is a reserved root name in every Terraform-protocol
			// host, and OpenTofu refuses to load a schema that declares it.
			"lifecycle_state": schema.StringAttribute{Computed: true},
			"content_digest":  schema.StringAttribute{Computed: true},
		},
	}
}

func (r *qualityResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data type", fmt.Sprintf("Expected *client.Client, got %T", req.ProviderData))
		return
	}
	r.client = c
}

// qualityBody checks the declared body is a JSON object. That is a statement
// about the wire shape, not about admissibility — whether the body is a valid
// resource of its kind is the authority's answer alone.
func qualityBody(m *qualityResourceModel, diags *diag.Diagnostics) (json.RawMessage, bool) {
	raw := m.Body.ValueString()
	var object map[string]any
	if err := json.Unmarshal([]byte(raw), &object); err != nil || object == nil {
		diags.AddAttributeError(path.Root("body"), "Invalid body", "body must be a JSON object — write it with jsonencode({ ... }).")
		return nil, false
	}
	return json.RawMessage(raw), true
}

// commit plans the declaration against expectedRevision and applies exactly the
// plan the authority computed.
func (r *qualityResource) commit(ctx context.Context, m *qualityResourceModel, body json.RawMessage, expectedRevision int, diags *diag.Diagnostics) {
	workspaceID := stringOrEmpty(m.WorkspaceID)
	draft := client.QualityConfigurationDraft{
		Kind:        m.Kind.ValueString(),
		ResourceID:  m.ResourceID.ValueString(),
		DisplayName: m.DisplayName.ValueString(),
		Body:        body,
	}
	plan, err := r.client.PlanQualityConfiguration(ctx, draft, expectedRevision, workspaceID)
	if err != nil {
		diags.Append(r.client.Diagnostics(err)...)
		return
	}
	revision, err := r.client.ApplyQualityConfiguration(ctx, plan, workspaceID)
	if err != nil {
		diags.Append(r.client.Diagnostics(err)...)
		return
	}
	applyQualityRevision(m, revision)
}

func applyQualityRevision(m *qualityResourceModel, revision *client.QualityConfigurationRevision) {
	m.WorkspaceID = types.StringValue(revision.WorkspaceID)
	m.Revision = types.Int64Value(int64(revision.Revision))
	m.Lifecycle = types.StringValue(revision.Lifecycle)
	m.ContentDigest = types.StringValue(revision.ContentDigest)
}

func (r *qualityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m qualityResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, ok := qualityBody(&m, &resp.Diagnostics)
	if !ok {
		return
	}
	head, err := r.client.GetQualityConfiguration(ctx, m.Kind.ValueString(), m.ResourceID.ValueString(), stringOrEmpty(m.WorkspaceID))
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	expectedRevision := 0
	if head != nil {
		if head.Lifecycle == "active" {
			resp.Diagnostics.AddError("Quality resource already exists",
				fmt.Sprintf("%s %q is live at revision %d. Import it (`tofu import <address> %s/%s`) instead of creating over it.",
					head.Kind, head.ResourceID, head.Revision, head.Kind, head.ResourceID))
			return
		}
		// A deactivated head: its successor is what reactivates it, and the
		// authority fences that commit on the head it was planned against.
		expectedRevision = head.Revision
	}
	r.commit(ctx, &m, body, expectedRevision, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *qualityResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m, prior qualityResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, ok := qualityBody(&m, &resp.Diagnostics)
	if !ok {
		return
	}
	// Fenced on the revision this state was computed against, never on a fresh
	// read: a change someone else committed in between is refused by the
	// authority as a stale head instead of being silently overwritten.
	r.commit(ctx, &m, body, int(prior.Revision.ValueInt64()), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// qualityReadbackBody recovers the author's body from a stored resource.
func qualityReadbackBody(stored map[string]any) map[string]any {
	body := make(map[string]any, len(stored))
	for key, value := range stored {
		if _, owned := qualityAuthorityOwnedKeys[key]; !owned {
			body[key] = value
		}
	}
	return body
}

// qualityDeclaredBodyMatches reports whether every key the author declared
// reads back with the same value. Keys only the authority supplied (schema
// defaults) are not part of the declaration and are not drift; comparing them
// would re-plan every resource on every refresh.
func qualityDeclaredBodyMatches(declared types.String, readback map[string]any) bool {
	if declared.IsNull() || declared.IsUnknown() {
		return false
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(declared.ValueString()), &object); err != nil || object == nil {
		return false
	}
	for key, value := range object {
		if !reflect.DeepEqual(value, readback[key]) {
			return false
		}
	}
	return true
}

func (r *qualityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m qualityResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	head, err := r.client.GetQualityConfiguration(ctx, m.Kind.ValueString(), m.ResourceID.ValueString(), stringOrEmpty(m.WorkspaceID))
	if err != nil {
		var api *client.APIError
		if errors.As(err, &api) && api.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	// A deactivated head is a destroyed resource: planning it again writes the
	// successor that reactivates it.
	if head == nil || head.Lifecycle != "active" {
		resp.State.RemoveResource(ctx)
		return
	}
	body := qualityReadbackBody(head.Resource)
	if !qualityDeclaredBodyMatches(m.Body, body) {
		encoded, err := json.Marshal(body)
		if err != nil {
			resp.Diagnostics.AddError("Could not encode the Quality resource body", err.Error())
			return
		}
		m.Body = types.StringValue(string(encoded))
	}
	if name, _ := head.Resource["displayName"].(string); name != m.DisplayName.ValueString() {
		m.DisplayName = types.StringValue(name)
	}
	m.Kind = types.StringValue(head.Kind)
	m.ResourceID = types.StringValue(head.ResourceID)
	applyQualityRevision(&m, head)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *qualityResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m qualityResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.client.DeactivateQualityConfiguration(ctx, m.Kind.ValueString(), m.ResourceID.ValueString(), int(m.Revision.ValueInt64()), stringOrEmpty(m.WorkspaceID))
	if err != nil {
		var api *client.APIError
		if errors.As(err, &api) && api.Kind == client.KindNotFound {
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
	}
}

// ImportState takes `<kind>/<resource_id>`; the refresh that follows reads the
// head and fills everything else.
func (r *qualityResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	kind, resourceID, ok := strings.Cut(req.ID, "/")
	if !ok || kind == "" || resourceID == "" {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("expected <kind>/<resource_id>, got %q", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("kind"), kind)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("resource_id"), resourceID)...)
}
