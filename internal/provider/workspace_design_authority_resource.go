package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

type workspaceDesignAuthorityResource struct{ client *client.Client }

var _ resource.Resource = (*workspaceDesignAuthorityResource)(nil)
var _ resource.ResourceWithConfigure = (*workspaceDesignAuthorityResource)(nil)
var _ resource.ResourceWithImportState = (*workspaceDesignAuthorityResource)(nil)

func NewWorkspaceDesignAuthorityResource() resource.Resource {
	return &workspaceDesignAuthorityResource{}
}

type workspaceDesignAuthorityModel struct {
	WorkspaceID            types.String `tfsdk:"workspace_id"`
	Kind                   types.String `tfsdk:"authority_kind"`
	PrincipalID            types.String `tfsdk:"authority_principal_id"`
	SourceFormat           types.String `tfsdk:"authority_source_format"`
	ProvenanceRepository   types.String `tfsdk:"provenance_repository"`
	ProvenanceRef          types.String `tfsdk:"provenance_ref"`
	ProvenanceSourceDigest types.String `tfsdk:"provenance_source_digest"`
	ExpectedPlanHash       types.String `tfsdk:"expected_plan_hash"`
	ImportAttestations     types.String `tfsdk:"import_attestations"`
	Revision               types.Int64  `tfsdk:"revision"`
}

func (r *workspaceDesignAuthorityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_design_authority"
}
func (r *workspaceDesignAuthorityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{MarkdownDescription: "The canonical workspace design-authority policy. Transfers are revision-guarded and adoption is resolved by the Controller.", Attributes: map[string]schema.Attribute{
		"workspace_id":             schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
		"authority_kind":           schema.StringAttribute{Required: true},
		"authority_principal_id":   schema.StringAttribute{Optional: true},
		"authority_source_format":  schema.StringAttribute{Optional: true},
		"provenance_repository":    schema.StringAttribute{Optional: true, Computed: true},
		"provenance_ref":           schema.StringAttribute{Optional: true, Computed: true},
		"provenance_source_digest": schema.StringAttribute{Optional: true, Computed: true},
		"expected_plan_hash":       schema.StringAttribute{Required: true},
		"import_attestations":      schema.StringAttribute{Required: true, Sensitive: true, MarkdownDescription: "JSON array of signed attestations returned by pure Product imports."},
		"revision":                 schema.Int64Attribute{Computed: true},
	}}
}
func (r *workspaceDesignAuthorityResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *workspaceDesignAuthorityResource) write(ctx context.Context, m *workspaceDesignAuthorityModel, set func(context.Context, any) diag.Diagnostics, addError func(string, string)) {
	workspaceID := stringOrEmpty(m.WorkspaceID)
	if workspaceID == "" {
		workspaceID = r.client.DefaultWorkspaceID()
	}
	current, err := r.client.ReadWorkspaceDesignAuthority(ctx, workspaceID)
	if err != nil {
		addError("Could not read workspace design authority", err.Error())
		return
	}
	var ids []string
	if err := json.Unmarshal([]byte(m.ImportAttestations.ValueString()), &ids); err != nil {
		addError("Invalid import_attestations", err.Error())
		return
	}
	desired := client.WorkspaceDesignAuthority{Kind: m.Kind.ValueString(), PrincipalID: stringOrEmpty(m.PrincipalID), SourceFormat: stringOrEmpty(m.SourceFormat)}
	out, err := r.client.TransferWorkspaceDesignAuthority(ctx, client.WorkspaceDesignAuthorityTransferRequest{Authority: desired, DesignChange: client.WorkspaceDesignChange{ExpectedPolicyRevision: current.Revision, ExpectedPlanHash: m.ExpectedPlanHash.ValueString()}, ImportAttestations: ids}, workspaceID)
	if err != nil {
		addError("Could not transfer workspace design authority", err.Error())
		return
	}
	if out.Outcome != "applied" || out.Policy == nil {
		addError("Workspace design authority transfer refused", out.Code+": "+out.Reason)
		return
	}
	m.WorkspaceID = types.StringValue(out.Policy.WorkspaceID)
	m.Revision = types.Int64Value(int64(out.Policy.Revision))
	m.Kind = types.StringValue(out.Policy.Authority.Kind)
	if out.Policy.Authority.PrincipalID != "" {
		m.PrincipalID = types.StringValue(out.Policy.Authority.PrincipalID)
	} else {
		m.PrincipalID = types.StringNull()
	}
	if out.Policy.Authority.SourceFormat != "" {
		m.SourceFormat = types.StringValue(out.Policy.Authority.SourceFormat)
	} else {
		m.SourceFormat = types.StringNull()
	}
	applyDesignProvenance(m, out.Policy)
	_ = set(ctx, m)
}
func (r *workspaceDesignAuthorityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m workspaceDesignAuthorityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &m, resp.State.Set, resp.Diagnostics.AddError)
}
func (r *workspaceDesignAuthorityResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m workspaceDesignAuthorityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &m, resp.State.Set, resp.Diagnostics.AddError)
}
func (r *workspaceDesignAuthorityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m workspaceDesignAuthorityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.ReadWorkspaceDesignAuthority(ctx, stringOrEmpty(m.WorkspaceID))
	if err != nil {
		var api *client.APIError
		if errors.As(err, &api) && api.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	m.WorkspaceID = types.StringValue(p.WorkspaceID)
	m.Revision = types.Int64Value(int64(p.Revision))
	m.Kind = types.StringValue(p.Authority.Kind)
	if p.Authority.PrincipalID != "" {
		m.PrincipalID = types.StringValue(p.Authority.PrincipalID)
	} else {
		m.PrincipalID = types.StringNull()
	}
	if p.Authority.SourceFormat != "" {
		m.SourceFormat = types.StringValue(p.Authority.SourceFormat)
	} else {
		m.SourceFormat = types.StringNull()
	}
	applyDesignProvenance(&m, p)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func applyDesignProvenance(m *workspaceDesignAuthorityModel, p *client.WorkspaceDesignPolicy) {
	if p.Provenance == nil {
		m.ProvenanceRepository = types.StringNull()
		m.ProvenanceRef = types.StringNull()
		m.ProvenanceSourceDigest = types.StringNull()
		return
	}
	if p.Provenance.Repository != "" {
		m.ProvenanceRepository = types.StringValue(p.Provenance.Repository)
	} else {
		m.ProvenanceRepository = types.StringNull()
	}
	if p.Provenance.Ref != "" {
		m.ProvenanceRef = types.StringValue(p.Provenance.Ref)
	} else {
		m.ProvenanceRef = types.StringNull()
	}
	if p.Provenance.SourceDigest != "" {
		m.ProvenanceSourceDigest = types.StringValue(p.Provenance.SourceDigest)
	} else {
		m.ProvenanceSourceDigest = types.StringNull()
	}
}
func (r *workspaceDesignAuthorityResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError("Workspace design authority cannot be deleted", "Transfer the workspace back to console_managed or remove it from provider state.")
}
func (r *workspaceDesignAuthorityResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), req.ID)...)
}
