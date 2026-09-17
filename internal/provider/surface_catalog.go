// surface_catalog.go is the SOLE catalog of the Merulan provider's registered
// surface: every resource and data source, its constructor, its lifecycle
// semantics, and the actual Merulan REST command edges it invokes. Provider
// registration (provider.go Resources()/DataSources()), the machine-readable
// manifest (generated/provider-surface.json), the generated documentation
// (docs/), and the README's generated provider-surface block all consume THIS
// catalog — none maintains a second list, so a symbol cannot drift between
// registration and documentation.
//
// The catalog is drift-proof in both directions:
//   - surface_catalog_test.go proves every entry registers exactly once, every
//     declared command edge resolves to the same method/path in the Core
//     Command Registry source, and the committed manifest/README/docs match a
//     fresh render of this catalog;
//   - surface_catalog_http_test.go proves each declared command edge matches
//     the HTTP method/path the resource or data source ACTUALLY sends (an
//     observed-recorder harness), so a resolvable but false edge is red.
//
// Installed state is deliberately ABSENT: no registered resource or data
// source calls `templates.installedState`, so the OpenTofu surface for it is
// `not_exposed` (the capability matrix derives that from this catalog's
// absence). Do not add a fixture-only mirror here without a real provider
// caller and a provider→Hono proof.
//
// The catalog carries NO store client and NO secret: it is build metadata over
// an API-only provider.
package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// SurfaceKind discriminates the two registerable symbol kinds.
type SurfaceKind string

const (
	SurfaceKindResource   SurfaceKind = "resource"
	SurfaceKindDataSource SurfaceKind = "data-source"
)

// CommandEdge is one REST command the symbol actually invokes: the Core
// Command Registry command id plus the HTTP method and registry-style path
// template it is published under by the Merulan API.
type CommandEdge struct {
	Command string `json:"command"`
	Method  string `json:"method"`
	Path    string `json:"path"`
}

// SurfaceEntry is one registered provider symbol. Exactly one of NewResource /
// NewDataSource is set, matching Kind; TypeName is the full Terraform type
// name the constructor's Metadata emits under provider type "merulan".
type SurfaceEntry struct {
	Kind      SurfaceKind   `json:"kind"`
	TypeName  string        `json:"symbol"`
	Lifecycle string        `json:"lifecycle"`
	Commands  []CommandEdge `json:"commands"`

	NewResource   func() resource.Resource     `json:"-"`
	NewDataSource func() datasource.DataSource `json:"-"`
}

// Shared command edges (one definition per registry edge; symbols that call
// the same command reference the same values).
var (
	edgeTemplatesInstall                 = CommandEdge{Command: "templates.install", Method: "POST", Path: "/templates/install"}
	edgeTemplatesProvenance              = CommandEdge{Command: "templates.provenance", Method: "GET", Path: "/templates/provenance/:installationId"}
	edgeTemplatesPlan                    = CommandEdge{Command: "templates.plan", Method: "POST", Path: "/templates/plan"}
	edgeTemplatesUpgradePreview          = CommandEdge{Command: "templates.upgradePreview", Method: "POST", Path: "/templates/upgrade-preview"}
	edgeTemplatesUpgradeApply            = CommandEdge{Command: "templates.upgradeApply", Method: "POST", Path: "/templates/upgrade-apply"}
	edgeTemplatesListInstalled           = CommandEdge{Command: "templates.listInstalled", Method: "GET", Path: "/templates/installed"}
	edgeTemplatesList                    = CommandEdge{Command: "templates.list", Method: "GET", Path: "/templates"}
	edgeTemplatesInspect                 = CommandEdge{Command: "templates.inspect", Method: "GET", Path: "/templates/:key"}
	edgeTemplatesChildEvidence           = CommandEdge{Command: "templates.childEvidence", Method: "GET", Path: "/templates/:installationId/child-evidence"}
	edgeWorkspaceCreate                  = CommandEdge{Command: "workspace.create", Method: "POST", Path: "/workspaces"}
	edgeWorkspaceRead                    = CommandEdge{Command: "workspace.read", Method: "GET", Path: "/workspaces/:id"}
	edgeWorkspaceResolve                 = CommandEdge{Command: "workspace.resolve", Method: "GET", Path: "/workspaces"}
	edgeSidecarGateRead                  = CommandEdge{Command: "sidecar.gate.read", Method: "GET", Path: "/sidecar-gates/:gateId"}
	edgeConfigDescriptorRead             = CommandEdge{Command: "config.descriptor.read", Method: "GET", Path: "/config-descriptors/:id"}
	edgeConfigBindingUpsert              = CommandEdge{Command: "config.binding.upsert", Method: "POST", Path: "/workspace-config-bindings"}
	edgeConfigBindingRead                = CommandEdge{Command: "config.binding.read", Method: "GET", Path: "/workspace-config-bindings/:alias"}
	edgeOverridesUpsert                  = CommandEdge{Command: "overrides.upsert", Method: "POST", Path: "/overrides"}
	edgeOverridesRead                    = CommandEdge{Command: "overrides.read", Method: "GET", Path: "/overrides/:id"}
	edgeOverridesResolve                 = CommandEdge{Command: "overrides.resolve", Method: "GET", Path: "/overrides"}
	edgeOverridesDelete                  = CommandEdge{Command: "overrides.delete", Method: "DELETE", Path: "/overrides/:id"}
	edgeWorkspaceDesignApply             = CommandEdge{Command: "workspace.design.apply", Method: "POST", Path: "/workspace/design/apply"}
	edgeWorkspaceDesignAuthorityRead     = CommandEdge{Command: "workspace.design.authority.read", Method: "POST", Path: "/workspace/design/authority/read"}
	edgeWorkspaceDesignAuthorityTransfer = CommandEdge{Command: "workspace.design.authority.transfer", Method: "POST", Path: "/workspace/design/authority/transfer"}
	edgeProductsInspectInstalled         = CommandEdge{Command: "products.inspectInstalled", Method: "POST", Path: "/products/installed/inspect"}
	edgeWorkspaceDesignAdoptionImport    = CommandEdge{Command: "workspace.design.adoption.import", Method: "POST", Path: "/workspace/design/adoption/import"}
	edgeQualityConfigurationGet          = CommandEdge{Command: "quality.configuration.get", Method: "GET", Path: "/quality/configuration/:kind/:resourceId"}
	edgeQualityConfigurationPlan         = CommandEdge{Command: "quality.configuration.plan", Method: "POST", Path: "/quality/configuration/plans"}
	edgeQualityConfigurationApply        = CommandEdge{Command: "quality.configuration.apply", Method: "POST", Path: "/quality/configuration/revisions"}
	edgeQualityConfigurationDeactivate   = CommandEdge{Command: "quality.configuration.deactivate", Method: "POST", Path: "/quality/configuration/deactivations"}
)

// overrideEdges is the shared edge set of the four operator-override resources
// (one implementation parameterized by resourceType — same command edges).
func overrideEdges() []CommandEdge {
	return []CommandEdge{edgeOverridesUpsert, edgeOverridesRead, edgeOverridesResolve, edgeOverridesDelete}
}

const overrideLifecycle = "create/update = idempotent (installation_id, resource_type, construct_key) upsert with expected_revision stale guard; read = by override id; delete = server removal with expected_revision; import = override UUID or installation_id/resource_type/construct_key composite"

// SurfaceCatalog returns the complete provider surface. It is the single
// source registration, manifest, docs, and the README block are derived from.
func SurfaceCatalog() []SurfaceEntry {
	return []SurfaceEntry{
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_product_installation",
			Lifecycle:   "create/update = canonical workspace plan apply with exact hash and policy revision; read = authoritative installed Product inspection; import = state-only installation UUID; delete = typed-unsupported",
			Commands:    []CommandEdge{edgeWorkspaceDesignAuthorityRead, edgeWorkspaceDesignApply, edgeProductsInspectInstalled, edgeWorkspaceDesignAdoptionImport},
			NewResource: NewProductInstallationResource,
		},
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_workspace_design_authority",
			Lifecycle:   "create/update = revision-guarded authority transfer with server-resolved adoption; read = current policy; import = state-only workspace UUID; delete = typed-unsupported",
			Commands:    []CommandEdge{edgeWorkspaceDesignAuthorityRead, edgeWorkspaceDesignAuthorityTransfer},
			NewResource: NewWorkspaceDesignAuthorityResource,
		},
		{
			Kind:     SurfaceKindResource,
			TypeName: "merulan_template_installation",
			Lifecycle: "create = install into a workspace namespace; read = provenance refresh augmented with plan drift; " +
				"update = preview-then-apply upgrade with a compare-and-set stale guard; delete = typed-unsupported (remove in the app); " +
				"import = installation UUID or workspace_id/template_key/namespace (provenance-first)",
			Commands: []CommandEdge{
				edgeTemplatesInstall,
				edgeTemplatesProvenance,
				edgeTemplatesPlan,
				edgeTemplatesUpgradePreview,
				edgeTemplatesUpgradeApply,
				edgeTemplatesListInstalled,
			},
			NewResource: NewTemplateInstallationResource,
		},
		{
			Kind:     SurfaceKindResource,
			TypeName: "merulan_workspace",
			Lifecycle: "create = workspace stack from a bootstrap blueprint; read = refresh by id; " +
				"update = immutable (typed-unsupported); delete = typed-unsupported; import = workspace UUID or owner_org_id/slug",
			Commands:    []CommandEdge{edgeWorkspaceCreate, edgeWorkspaceRead, edgeWorkspaceResolve},
			NewResource: NewWorkspaceResource,
		},
		{
			Kind:     SurfaceKindResource,
			TypeName: "merulan_workspace_config_binding",
			Lifecycle: "create/update = idempotent alias upsert; read = by alias; " +
				"delete = typed-unsupported (unbind in the app); import = alias passthrough",
			Commands:    []CommandEdge{edgeConfigBindingUpsert, edgeConfigBindingRead},
			NewResource: NewWorkspaceConfigBindingResource,
		},
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_dashboard_override",
			Lifecycle:   overrideLifecycle,
			Commands:    overrideEdges(),
			NewResource: NewDashboardOverrideResource,
		},
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_workflow_override",
			Lifecycle:   overrideLifecycle,
			Commands:    overrideEdges(),
			NewResource: NewWorkflowOverrideResource,
		},
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_agent_override",
			Lifecycle:   overrideLifecycle,
			Commands:    overrideEdges(),
			NewResource: NewAgentOverrideResource,
		},
		{
			Kind:        SurfaceKindResource,
			TypeName:    "merulan_ontology_field_override",
			Lifecycle:   overrideLifecycle,
			Commands:    overrideEdges(),
			NewResource: NewOntologyFieldOverrideResource,
		},
		{
			Kind:     SurfaceKindResource,
			TypeName: "merulan_quality_resource",
			Lifecycle: "create/update = plan then apply through the one configuration authority, fenced on the state revision " +
				"(create over a live head is refused; over a deactivated head it reactivates); read = published head by kind and resource_id; " +
				"delete = deactivation writes an inactive successor, never a removal; import = kind/resource_id",
			Commands: []CommandEdge{
				edgeQualityConfigurationGet,
				edgeQualityConfigurationPlan,
				edgeQualityConfigurationApply,
				edgeQualityConfigurationDeactivate,
			},
			NewResource: NewQualityResource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_template_package",
			Lifecycle:     "read-only: inspect one marketplace package by key",
			Commands:      []CommandEdge{edgeTemplatesInspect},
			NewDataSource: NewTemplatePackageDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_template_packages",
			Lifecycle:     "read-only: list visible marketplace packages",
			Commands:      []CommandEdge{edgeTemplatesList},
			NewDataSource: NewTemplatePackagesDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_sidecar_gate",
			Lifecycle:     "read-only: one sidecar gate read-model; fails closed when require_satisfied is true",
			Commands:      []CommandEdge{edgeSidecarGateRead},
			NewDataSource: NewSidecarGateDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_sender_identity",
			Lifecycle:     "read-only: secret-free sender-identity config descriptor by composite id",
			Commands:      []CommandEdge{edgeConfigDescriptorRead},
			NewDataSource: NewSenderIdentityDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_provider_connection",
			Lifecycle:     "read-only: secret-free provider-connection config descriptor by composite id",
			Commands:      []CommandEdge{edgeConfigDescriptorRead},
			NewDataSource: NewProviderConnectionDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_channel_config",
			Lifecycle:     "read-only: secret-free channel config descriptor by composite id",
			Commands:      []CommandEdge{edgeConfigDescriptorRead},
			NewDataSource: NewChannelConfigDataSource,
		},
		{
			Kind:          SurfaceKindDataSource,
			TypeName:      "merulan_template_installation_child_evidence",
			Lifecycle:     "read-only: one page of package-owned child evidence for an installation (cursor-walked by the caller)",
			Commands:      []CommandEdge{edgeTemplatesChildEvidence},
			NewDataSource: NewChildEvidenceDataSource,
		},
	}
}

// --- manifest -----------------------------------------------------------------

// surfaceManifest is the machine-readable projection of the catalog. It is the
// literal Go-owned input the docs-corpus interface-capability matrix consumes
// (packages/opentofu-provider/generated/provider-surface.json). No timestamp,
// no filesystem path, no secret, no store coordinate.
type surfaceManifest struct {
	SchemaVersion   int                    `json:"schemaVersion"`
	ProviderType    string                 `json:"providerType"`
	ProviderAddress string                 `json:"providerAddress"`
	Source          string                 `json:"source"`
	Resources       []surfaceManifestEntry `json:"resources"`
	DataSources     []surfaceManifestEntry `json:"dataSources"`
}

type surfaceManifestEntry struct {
	Symbol    string        `json:"symbol"`
	Lifecycle string        `json:"lifecycle"`
	Commands  []CommandEdge `json:"commands"`
}

// SurfaceManifestJSON renders the deterministic manifest: entries sorted by
// symbol within each kind, command edges sorted by command id, two-space
// indentation, trailing newline.
func SurfaceManifestJSON() ([]byte, error) {
	manifest := surfaceManifest{
		SchemaVersion:   1,
		ProviderType:    "merulan",
		ProviderAddress: "registry.terraform.io/merulan-org/merulan",
		Source:          "internal/provider/surface_catalog.go",
		Resources:       []surfaceManifestEntry{},
		DataSources:     []surfaceManifestEntry{},
	}
	for _, e := range SurfaceCatalog() {
		entry := surfaceManifestEntry{Symbol: e.TypeName, Lifecycle: e.Lifecycle, Commands: sortedEdges(e.Commands)}
		switch e.Kind {
		case SurfaceKindResource:
			manifest.Resources = append(manifest.Resources, entry)
		case SurfaceKindDataSource:
			manifest.DataSources = append(manifest.DataSources, entry)
		default:
			return nil, fmt.Errorf("surface entry %q has unknown kind %q", e.TypeName, e.Kind)
		}
	}
	sort.Slice(manifest.Resources, func(i, j int) bool { return manifest.Resources[i].Symbol < manifest.Resources[j].Symbol })
	sort.Slice(manifest.DataSources, func(i, j int) bool { return manifest.DataSources[i].Symbol < manifest.DataSources[j].Symbol })

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sortedEdges(edges []CommandEdge) []CommandEdge {
	out := make([]CommandEdge, len(edges))
	copy(out, edges)
	sort.Slice(out, func(i, j int) bool { return out[i].Command < out[j].Command })
	return out
}

// --- README block ---------------------------------------------------------------

// Markers delimiting the generated provider-surface block in README.md. Only
// the content BETWEEN the markers is generated; narrative outside it stays
// hand-authored.
const (
	ReadmeSurfaceBeginMarker = "<!-- BEGIN provider-surface (generated from internal/provider/surface_catalog.go via `make generate` — do not edit) -->"
	ReadmeSurfaceEndMarker   = "<!-- END provider-surface -->"
)

// ReadmeSurfaceBlock renders the generated README provider-surface block
// (excluding the markers themselves).
func ReadmeSurfaceBlock() string {
	var resources, dataSources []SurfaceEntry
	for _, e := range SurfaceCatalog() {
		if e.Kind == SurfaceKindResource {
			resources = append(resources, e)
		} else {
			dataSources = append(dataSources, e)
		}
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].TypeName < resources[j].TypeName })
	sort.Slice(dataSources, func(i, j int) bool { return dataSources[i].TypeName < dataSources[j].TypeName })

	var b strings.Builder
	fmt.Fprintf(&b, "The provider registers **%d resources** and **%d data sources**, all API clients of the\n", len(resources), len(dataSources))
	b.WriteString("Merulan HTTP API (never a direct database client). Each symbol's REST command edges\n")
	b.WriteString("below are the Core Command Registry commands it actually invokes, proven against\n")
	b.WriteString("observed recorder method/path behavior (`surface_catalog_http_test.go`).\n")

	writeTable := func(title string, entries []SurfaceEntry) {
		fmt.Fprintf(&b, "\n### %s\n\n", title)
		b.WriteString("| Symbol | Lifecycle | REST command edges |\n")
		b.WriteString("|---|---|---|\n")
		for _, e := range entries {
			var edges []string
			for _, c := range sortedEdges(e.Commands) {
				edges = append(edges, fmt.Sprintf("`%s` (%s `%s`)", c.Command, c.Method, c.Path))
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", e.TypeName, e.Lifecycle, strings.Join(edges, " · "))
		}
	}
	writeTable("Resources", resources)
	writeTable("Data sources", dataSources)

	b.WriteString("\nDeliberate absence: **installed state** (`templates.installedState`) has no OpenTofu\n")
	b.WriteString("surface — no registered resource or data source calls it, so it is `not_exposed`\n")
	b.WriteString("in the generated interface-capability matrix. Regenerate this block, the manifest\n")
	b.WriteString("(`generated/provider-surface.json`), and `docs/` with `make generate`.\n")
	return b.String()
}
