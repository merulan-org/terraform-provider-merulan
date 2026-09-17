package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/merulan-org/terraform-provider-merulan/internal/client"
)

// sidecarGateDataSource implements the merulan_sidecar_gate data source. It reads a
// single sidecar gate by gate_id over the configured API client, surfacing the gate
// status and freshness. When require_satisfied is true and the gate is not satisfied,
// the data source fails closed with an operator-actionable diagnostic, letting HCL
// gate a launch operation on a verified satisfied capability.
type sidecarGateDataSource struct {
	client *client.Client
}

// Interface assertions: the data source is configurable (pulls the shared API
// client from provider data via the standard DataSourceData seam).
var (
	_ datasource.DataSource              = (*sidecarGateDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*sidecarGateDataSource)(nil)
)

// NewSidecarGateDataSource is the factory the provider registers.
func NewSidecarGateDataSource() datasource.DataSource {
	return &sidecarGateDataSource{}
}

// sidecarGateDataSourceModel maps the merulan_sidecar_gate schema to Go values.
// workspace_id and require_satisfied are Optional+Computed so the provider can
// store a resolved value (or null) even when the operator omits them.
type sidecarGateDataSourceModel struct {
	WorkspaceID           types.String `tfsdk:"workspace_id"`
	GateID                types.String `tfsdk:"gate_id"`
	PackageInstallationID types.String `tfsdk:"package_installation_id"`
	RequireSatisfied      types.Bool   `tfsdk:"require_satisfied"`
	Status                types.String `tfsdk:"status"`
	CheckedAt             types.String `tfsdk:"checked_at"`
	StaleReason           types.String `tfsdk:"stale_reason"`
	CapabilityVersion     types.String `tfsdk:"capability_version"`
	BlockingOperations    types.List   `tfsdk:"blocking_operations"`
}

func (d *sidecarGateDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_sidecar_gate"
}

func (d *sidecarGateDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Read-only inspection of a single Merulan sidecar gate by gate_id. " +
			"When require_satisfied is true the data source fails closed if the gate status is not " +
			"\"satisfied\", letting HCL express a hard production dependency on a verified satisfied " +
			"gate before a launch operation. When require_satisfied is false (default) a non-satisfied " +
			"status is recorded in state without error.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "Workspace to scope the gate read to. Falls back to the " +
					"provider's default_workspace_id when omitted.",
			},
			"gate_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Identifier of the sidecar gate to inspect (for example \"bulk-email-compliance\").",
			},
			"package_installation_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Narrows the gate check to a specific package installation when set.",
			},
			"require_satisfied": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "When true, the data source fails closed if the gate status is not " +
					"\"satisfied\". The error names the gate, status, stale_reason, and blocking_operations " +
					"so an operator can diagnose the unmet dependency. Defaults to false.",
			},
			"status": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "Current gate verdict: \"unavailable\", \"unsatisfied\", \"stale\", " +
					"or \"satisfied\".",
			},
			"checked_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "ISO 8601 timestamp of the last readiness probe.",
			},
			"stale_reason": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable reason the gate is not satisfied. Present when status is not \"satisfied\".",
			},
			"capability_version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Version of the capability the gate is checking, when reported by the server.",
			},
			"blocking_operations": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Operations the gate blocks when not satisfied.",
			},
		},
	}
}

// Configure pulls the shared *client.Client published by the provider. A nil
// ProviderData means the provider has not been configured yet (an expected early
// call), so it returns quietly; a wrong type is a provider bug and is surfaced.
func (d *sidecarGateDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

// Read inspects the requested sidecar gate. The read goes through the configured
// client, which carries the bearer token and the workspace header. A missing gate
// (404) is surfaced as an operator-actionable diagnostic. When require_satisfied is
// true and the gate is not "satisfied", the data source fails closed with a
// diagnostic naming the gate, status, stale_reason, and blocking_operations.
func (d *sidecarGateDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.client == nil {
		resp.Diagnostics.AddError(unconfiguredSummary, unconfiguredDetail)
		return
	}

	var config sidecarGateDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	gateID := config.GateID.ValueString()

	workspaceID := ""
	if !config.WorkspaceID.IsNull() && !config.WorkspaceID.IsUnknown() {
		workspaceID = config.WorkspaceID.ValueString()
	}

	pkgInstallID := ""
	if !config.PackageInstallationID.IsNull() && !config.PackageInstallationID.IsUnknown() {
		pkgInstallID = config.PackageInstallationID.ValueString()
	}

	gate, err := d.client.GetSidecarGate(ctx, gateID, workspaceID, pkgInstallID)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Kind == client.KindNotFound {
			// A 404 here is the server's installation-scope OWNERSHIP fence (PC-6) as much as
			// an unknown gate: when a package_installation_id is set, a sibling/foreign install
			// that does not belong to the caller's workspace fails closed as not-found (no leak).
			detail := fmt.Sprintf(
				"The Merulan API reports no sidecar gate with id %q in the configured workspace. "+
					"Confirm the gate_id and workspace_id.",
				gateID,
			)
			if pkgInstallID != "" {
				detail = fmt.Sprintf(
					"The Merulan API reports no sidecar gate with id %q for package_installation_id %q "+
						"in the configured workspace. The installation may belong to a different workspace "+
						"or company (it is fenced out, not leaked). Confirm the gate_id, workspace_id, and "+
						"package_installation_id.",
					gateID, pkgInstallID,
				)
			}
			resp.Diagnostics.AddError("Sidecar gate not found", detail)
			return
		}
		resp.Diagnostics.Append(d.client.Diagnostics(err)...)
		return
	}

	// Map read-model into state. workspace_id echoes the operator input (or stays
	// null/empty when the provider default was used).
	config.Status = types.StringValue(gate.Status)
	config.CheckedAt = types.StringValue(gate.CheckedAt)

	if gate.StaleReason != "" {
		config.StaleReason = types.StringValue(gate.StaleReason)
	} else {
		config.StaleReason = types.StringNull()
	}

	if gate.CapabilityVersion != "" {
		config.CapabilityVersion = types.StringValue(gate.CapabilityVersion)
	} else {
		config.CapabilityVersion = types.StringNull()
	}

	ops, diags := types.ListValueFrom(ctx, types.StringType, gate.BlockingOperations)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	config.BlockingOperations = ops

	// Resolve require_satisfied: default false when null.
	requireSatisfied := false
	if !config.RequireSatisfied.IsNull() && !config.RequireSatisfied.IsUnknown() {
		requireSatisfied = config.RequireSatisfied.ValueBool()
	}
	config.RequireSatisfied = types.BoolValue(requireSatisfied)

	// Fail closed when require_satisfied is true and the gate is not satisfied. This
	// lets HCL express a hard production dependency: a launch operation references
	// this data source and relies on it erroring when the gate is not met.
	if requireSatisfied && gate.Status != "satisfied" {
		parts := []string{
			fmt.Sprintf("gate %q status is %q", gateID, gate.Status),
		}
		if gate.StaleReason != "" {
			parts = append(parts, fmt.Sprintf("stale_reason: %s", gate.StaleReason))
		}
		if len(gate.BlockingOperations) > 0 {
			parts = append(parts, fmt.Sprintf("blocking_operations: [%s]", strings.Join(gate.BlockingOperations, ", ")))
		}
		resp.Diagnostics.AddError(
			"Sidecar gate not satisfied",
			strings.Join(parts, "; "),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}
