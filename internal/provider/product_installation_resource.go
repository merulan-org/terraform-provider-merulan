package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

type productInstallationResource struct{ client *client.Client }

var _ resource.Resource = (*productInstallationResource)(nil)
var _ resource.ResourceWithConfigure = (*productInstallationResource)(nil)
var _ resource.ResourceWithImportState = (*productInstallationResource)(nil)
var _ resource.ResourceWithModifyPlan = (*productInstallationResource)(nil)

func NewProductInstallationResource() resource.Resource { return &productInstallationResource{} }

type productInstallationModel struct {
	WorkspaceKey      types.String `tfsdk:"workspace_key"`
	Namespace         types.String `tfsdk:"namespace"`
	ProductKey        types.String `tfsdk:"product_key"`
	ProductVersion    types.String `tfsdk:"product_version"`
	ManifestDigest    types.String `tfsdk:"manifest_digest"`
	ProfileKey        types.String `tfsdk:"profile_key"`
	ProfileVersion    types.String `tfsdk:"profile_version"`
	Settings          types.String `tfsdk:"settings"`
	Bindings          types.String `tfsdk:"bindings"`
	Sources           types.String `tfsdk:"sources"`
	InputSlots        types.String `tfsdk:"input_slots"`
	PlanHash          types.String `tfsdk:"plan_hash"`
	InstallationID    types.String `tfsdk:"installation_id"`
	LifecycleState    types.String `tfsdk:"lifecycle_state"`
	ImportAttestation types.String `tfsdk:"import_attestation"`
}

func (r *productInstallationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_product_installation"
}

func (r *productInstallationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	use := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{MarkdownDescription: "One exact Product installation applied through the canonical workspace design Controller.", Attributes: map[string]schema.Attribute{
		"workspace_key":      schema.StringAttribute{Required: true},
		"namespace":          schema.StringAttribute{Required: true},
		"product_key":        schema.StringAttribute{Required: true},
		"product_version":    schema.StringAttribute{Required: true},
		"manifest_digest":    schema.StringAttribute{Required: true},
		"profile_key":        schema.StringAttribute{Optional: true},
		"profile_version":    schema.StringAttribute{Optional: true},
		"settings":           schema.StringAttribute{Required: true, MarkdownDescription: "JSON object of configuration settings."},
		"bindings":           schema.StringAttribute{Required: true, MarkdownDescription: "JSON object of binding answers."},
		"sources":            schema.StringAttribute{Required: true, MarkdownDescription: "JSON array of semantic-role Source pins."},
		"input_slots":        schema.StringAttribute{Required: true, MarkdownDescription: "JSON object of input-slot answers."},
		"plan_hash":          schema.StringAttribute{Computed: true},
		"installation_id":    schema.StringAttribute{Computed: true, PlanModifiers: use},
		"lifecycle_state":    schema.StringAttribute{Computed: true, PlanModifiers: use},
		"import_attestation": schema.StringAttribute{Computed: true, Sensitive: true, PlanModifiers: use},
	}}
}

func (r *productInstallationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *productInstallationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var m productInstallationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for _, value := range []types.String{
		m.WorkspaceKey, m.Namespace, m.ProductKey, m.ProductVersion, m.ManifestDigest,
		m.Settings, m.Bindings, m.Sources, m.InputSlots,
	} {
		if value.IsUnknown() {
			return
		}
	}
	if m.ProfileKey.IsUnknown() || m.ProfileVersion.IsUnknown() {
		return
	}
	intent, err := intentFromModel(m)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Product installation configuration", err.Error())
		return
	}
	hash, err := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{intent})
	if err != nil {
		resp.Diagnostics.AddError("Could not hash Product installation plan", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("plan_hash"), hash)...)
}

func decodeJSON[T any](raw types.String, fallback T) (T, error) {
	if raw.IsNull() || raw.IsUnknown() || raw.ValueString() == "" {
		return fallback, nil
	}
	var out T
	if err := json.Unmarshal([]byte(raw.ValueString()), &out); err != nil {
		return out, err
	}
	return out, nil
}

func intentFromModel(m productInstallationModel) (client.WorkspaceInstallationIntent, error) {
	settings, err := decodeJSON(m.Settings, map[string]any{})
	if err != nil {
		return client.WorkspaceInstallationIntent{}, fmt.Errorf("settings: %w", err)
	}
	bindings, err := decodeJSON(m.Bindings, map[string]string{})
	if err != nil {
		return client.WorkspaceInstallationIntent{}, fmt.Errorf("bindings: %w", err)
	}
	sources, err := decodeJSON(m.Sources, []client.WorkspaceSource{})
	if err != nil {
		return client.WorkspaceInstallationIntent{}, fmt.Errorf("sources: %w", err)
	}
	inputSlots, err := decodeJSON(m.InputSlots, map[string]string{})
	if err != nil {
		return client.WorkspaceInstallationIntent{}, fmt.Errorf("input_slots: %w", err)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].SemanticRole < sources[j].SemanticRole })
	var profile *client.ProductProfile
	if !m.ProfileKey.IsNull() && m.ProfileKey.ValueString() != "" {
		profile = &client.ProductProfile{ProfileKey: m.ProfileKey.ValueString(), ProfileVersion: m.ProfileVersion.ValueString()}
	}
	return client.WorkspaceInstallationIntent{Namespace: m.Namespace.ValueString(), ProductKey: m.ProductKey.ValueString(), ProductVersion: m.ProductVersion.ValueString(), ManifestDigest: m.ManifestDigest.ValueString(), Profile: profile, Settings: settings, Bindings: bindings, Sources: sources, InputSlots: inputSlots}, nil
}

func workspacePlanHash(workspaceKey string, installations []client.WorkspaceInstallationIntent) (string, error) {
	sort.Slice(installations, func(i, j int) bool { return installations[i].Namespace < installations[j].Namespace })
	raw, err := json.Marshal(map[string]any{"planSchemaVersion": 1, "workspaceKey": workspaceKey, "installations": installations})
	if err != nil {
		return "", err
	}
	var canonical any
	if err := json.Unmarshal(raw, &canonical); err != nil {
		return "", err
	}
	raw, err = json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func exactInstalledPlanAlreadyApplied(m productInstallationModel) (bool, error) {
	if m.InstallationID.IsNull() || m.InstallationID.IsUnknown() || m.InstallationID.ValueString() == "" ||
		m.PlanHash.IsNull() || m.PlanHash.IsUnknown() || m.PlanHash.ValueString() == "" {
		return false, nil
	}
	intent, err := intentFromModel(m)
	if err != nil {
		return false, err
	}
	desiredHash, err := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{intent})
	if err != nil {
		return false, err
	}
	return desiredHash == m.PlanHash.ValueString(), nil
}

func intentFromInspection(read *client.ProductInstalledInspection) (client.WorkspaceInstallationIntent, bool) {
	if read.Configuration == nil {
		return client.WorkspaceInstallationIntent{}, false
	}
	i := read.Root.Installation
	cfg := read.Configuration.Configuration
	var profile *client.ProductProfile
	if cfg.ProfileKey != "" {
		profile = &client.ProductProfile{ProfileKey: cfg.ProfileKey, ProfileVersion: cfg.ProfileVersion}
	}
	sources := make([]client.WorkspaceSource, 0, len(read.Configuration.Pins))
	for _, pin := range read.Configuration.Pins {
		sources = append(sources, client.WorkspaceSource{
			SemanticRole:      pin.SemanticRole,
			InstalledSourceID: pin.InstalledSourceID,
		})
	}
	sort.Slice(sources, func(a, b int) bool { return sources[a].SemanticRole < sources[b].SemanticRole })
	inputSlots := map[string]string{}
	for slot, value := range cfg.InputSlotSatisfactions {
		if value.InstalledSourceID != "" {
			inputSlots[slot] = value.InstalledSourceID
		} else if value.Role != "" {
			inputSlots[slot] = value.Role
		}
	}
	return client.WorkspaceInstallationIntent{
		Namespace:      i.Namespace,
		ProductKey:     i.ProductKey,
		ProductVersion: i.ProductVersion,
		ManifestDigest: i.ManifestDigest,
		Profile:        profile,
		Settings:       cfg.CurrentSettings,
		Bindings:       cfg.InstalledBindings,
		Sources:        sources,
		InputSlots:     inputSlots,
	}, true
}

func (r *productInstallationResource) write(ctx context.Context, m *productInstallationModel, respState *tfsdk.State, addError func(string, string)) {
	intent, err := intentFromModel(*m)
	if err != nil {
		addError("Invalid Product installation configuration", err.Error())
		return
	}
	hash, err := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{intent})
	if err != nil {
		addError("Could not hash Product installation plan", err.Error())
		return
	}
	policy, err := r.client.ReadWorkspaceDesignAuthority(ctx, m.WorkspaceKey.ValueString())
	if err != nil {
		addError("Could not read workspace design authority", err.Error())
		return
	}
	result, err := r.client.ApplyWorkspaceDesign(ctx, client.WorkspaceDesignApplyRequest{PlanSchemaVersion: 1, WorkspaceKey: m.WorkspaceKey.ValueString(), PlanHash: hash, Installations: []client.WorkspaceInstallationIntent{intent}, DesignChange: client.WorkspaceDesignChange{ExpectedPolicyRevision: policy.Revision, ExpectedPlanHash: hash}}, m.WorkspaceKey.ValueString())
	if err != nil {
		addError("Could not apply Product installation", err.Error())
		return
	}
	if len(result.Installations) != 1 {
		addError("Incomplete Product installation readback", "Controller did not return exactly one applied installation")
		return
	}
	m.PlanHash = types.StringValue(result.PlanHash)
	m.InstallationID = types.StringValue(result.Installations[0].InstallationID)
	m.LifecycleState = types.StringValue(result.Installations[0].LifecycleState)
	// A normal create has no adoption-import attestation. The attribute is computed because an
	// explicit `tofu import` writes one, but every computed value must still be known after apply.
	// Preserve imported attestations on Read; make the create result explicitly null here.
	m.ImportAttestation = types.StringNull()
	_ = respState.Set(ctx, m)
}

func (r *productInstallationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m productInstallationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &m, &resp.State, resp.Diagnostics.AddError)
}
func (r *productInstallationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m productInstallationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	alreadyApplied, err := exactInstalledPlanAlreadyApplied(m)
	if err != nil {
		resp.Diagnostics.AddError("Could not compare Product installation plan", err.Error())
		return
	}
	if alreadyApplied {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	if !m.InstallationID.IsNull() && !m.InstallationID.IsUnknown() && m.InstallationID.ValueString() != "" {
		live, inspectErr := r.client.InspectInstalledProduct(ctx, m.InstallationID.ValueString(), m.WorkspaceKey.ValueString())
		if inspectErr != nil {
			resp.Diagnostics.AddError("Could not inspect imported Product installation", inspectErr.Error())
			return
		}
		actual, complete := intentFromInspection(live)
		if complete {
			desired, desiredErr := intentFromModel(m)
			if desiredErr != nil {
				resp.Diagnostics.AddError("Invalid Product installation configuration", desiredErr.Error())
				return
			}
			desiredHash, desiredErr := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{desired})
			actualHash, actualErr := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{actual})
			if desiredErr != nil || actualErr != nil {
				resp.Diagnostics.AddError("Could not compare imported Product installation", fmt.Sprint(desiredErr, actualErr))
				return
			}
			if desiredHash == actualHash {
				m.PlanHash = types.StringValue(desiredHash)
				m.LifecycleState = types.StringValue(live.Root.Installation.LifecycleState)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
				return
			}
		}
	}
	r.write(ctx, &m, &resp.State, resp.Diagnostics.AddError)
}

func (r *productInstallationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	var m productInstallationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.WorkspaceKey.IsNull() || m.WorkspaceKey.IsUnknown() || m.WorkspaceKey.ValueString() == "" {
		m.WorkspaceKey = types.StringValue(r.client.DefaultWorkspaceID())
	}
	read, err := r.client.InspectInstalledProduct(ctx, m.InstallationID.ValueString(), m.WorkspaceKey.ValueString())
	if err != nil {
		var api *client.APIError
		if errors.As(err, &api) && api.Kind == client.KindNotFound {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	i := read.Root.Installation
	m.Namespace = types.StringValue(i.Namespace)
	m.ProductKey = types.StringValue(i.ProductKey)
	m.ProductVersion = types.StringValue(i.ProductVersion)
	m.ManifestDigest = types.StringValue(i.ManifestDigest)
	m.LifecycleState = types.StringValue(i.LifecycleState)
	m.InstallationID = types.StringValue(i.InstallationID)
	if read.Configuration != nil {
		cfg := read.Configuration.Configuration
		if cfg.ProfileKey != "" {
			m.ProfileKey = types.StringValue(cfg.ProfileKey)
			m.ProfileVersion = types.StringValue(cfg.ProfileVersion)
		} else {
			m.ProfileKey = types.StringNull()
			m.ProfileVersion = types.StringNull()
		}
		settings, _ := json.Marshal(cfg.CurrentSettings)
		bindings, _ := json.Marshal(cfg.InstalledBindings)
		sources := make([]client.WorkspaceSource, 0, len(read.Configuration.Pins))
		for _, pin := range read.Configuration.Pins {
			sources = append(sources, client.WorkspaceSource{SemanticRole: pin.SemanticRole, InstalledSourceID: pin.InstalledSourceID})
		}
		sort.Slice(sources, func(a, b int) bool { return sources[a].SemanticRole < sources[b].SemanticRole })
		sourceJSON, _ := json.Marshal(sources)
		inputSlots := map[string]string{}
		for slot, value := range cfg.InputSlotSatisfactions {
			if value.InstalledSourceID != "" {
				inputSlots[slot] = value.InstalledSourceID
			} else if value.Role != "" {
				inputSlots[slot] = value.Role
			}
		}
		slotsJSON, _ := json.Marshal(inputSlots)
		m.Settings = types.StringValue(string(settings))
		m.Bindings = types.StringValue(string(bindings))
		m.Sources = types.StringValue(string(sourceJSON))
		m.InputSlots = types.StringValue(string(slotsJSON))
		if m.PlanHash.IsNull() || m.PlanHash.IsUnknown() || m.PlanHash.ValueString() == "" {
			intent, hashErr := intentFromModel(m)
			if hashErr == nil {
				if hash, e := workspacePlanHash(m.WorkspaceKey.ValueString(), []client.WorkspaceInstallationIntent{intent}); e == nil {
					m.PlanHash = types.StringValue(hash)
				}
			}
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *productInstallationResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddError("Product retirement through this resource is not supported", "Remove management with `tofu state rm`; no Merulan state was changed.")
}
func (r *productInstallationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}
	attestation, err := r.client.AttestWorkspaceDesignAdoptionImport(ctx, req.ID, "")
	if err != nil {
		resp.Diagnostics.Append(r.client.Diagnostics(err)...)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("installation_id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("import_attestation"), attestation)...)
}
