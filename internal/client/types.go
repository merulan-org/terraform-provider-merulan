package client

import "encoding/json"

type WorkspaceInstallationIntent struct {
	Namespace      string            `json:"namespace"`
	ProductKey     string            `json:"productKey"`
	ProductVersion string            `json:"productVersion"`
	ManifestDigest string            `json:"manifestDigest"`
	Profile        *ProductProfile   `json:"profile,omitempty"`
	Settings       map[string]any    `json:"settings"`
	Bindings       map[string]string `json:"bindings"`
	Sources        []WorkspaceSource `json:"sources"`
	InputSlots     map[string]string `json:"inputSlots"`
}

type ProductProfile struct {
	ProfileKey     string `json:"profileKey"`
	ProfileVersion string `json:"profileVersion"`
}

type WorkspaceSource struct {
	SemanticRole      string `json:"semanticRole"`
	InstalledSourceID string `json:"installedSourceId"`
}

type WorkspaceDesignApplyRequest struct {
	PlanSchemaVersion int                           `json:"planSchemaVersion"`
	WorkspaceKey      string                        `json:"workspaceKey"`
	PlanHash          string                        `json:"planHash"`
	Installations     []WorkspaceInstallationIntent `json:"installations"`
	DesignChange      WorkspaceDesignChange         `json:"designChange"`
}

type WorkspaceDesignChange struct {
	ExpectedPolicyRevision int    `json:"expectedPolicyRevision"`
	ExpectedPlanHash       string `json:"expectedPlanHash"`
}

type WorkspaceDesignApplyResult struct {
	PlanHash      string                               `json:"planHash"`
	Installations []WorkspaceDesignAppliedInstallation `json:"installations"`
}

type WorkspaceDesignAppliedInstallation struct {
	Namespace      string `json:"namespace"`
	ProductKey     string `json:"productKey"`
	ProductVersion string `json:"productVersion"`
	InstallationID string `json:"installationId"`
	LifecycleState string `json:"lifecycleState"`
}

type WorkspaceDesignPolicy struct {
	SchemaVersion int                      `json:"schemaVersion"`
	WorkspaceID   string                   `json:"workspaceId"`
	Revision      int                      `json:"revision"`
	Authority     WorkspaceDesignAuthority `json:"authority"`
	Provenance    *struct {
		Repository   string `json:"repository,omitempty"`
		Ref          string `json:"ref,omitempty"`
		SourceDigest string `json:"sourceDigest,omitempty"`
	} `json:"provenance,omitempty"`
}

type WorkspaceDesignAuthority struct {
	Kind         string `json:"kind"`
	PrincipalID  string `json:"principalId,omitempty"`
	SourceFormat string `json:"sourceFormat,omitempty"`
}

type WorkspaceDesignAuthorityTransferRequest struct {
	Authority          WorkspaceDesignAuthority `json:"authority"`
	DesignChange       WorkspaceDesignChange    `json:"designChange"`
	ImportAttestations []string                 `json:"importAttestations"`
}

type WorkspaceDesignAuthorityTransferResult struct {
	Outcome string                 `json:"outcome"`
	Policy  *WorkspaceDesignPolicy `json:"policy,omitempty"`
	Code    string                 `json:"code,omitempty"`
	Reason  string                 `json:"reason,omitempty"`
}

type ProductInstalledInspection struct {
	Root struct {
		Installation struct {
			InstallationID string `json:"id"`
			ProductKey     string `json:"productKey"`
			ProductVersion string `json:"productVersion"`
			Namespace      string `json:"namespace"`
			ManifestDigest string `json:"manifestDigest"`
			LifecycleState string `json:"lifecycleState"`
		} `json:"installation"`
	} `json:"root"`
	Configuration *struct {
		Configuration struct {
			ProfileKey             string            `json:"profileKey,omitempty"`
			ProfileVersion         string            `json:"profileVersion,omitempty"`
			CurrentSettings        map[string]any    `json:"currentSettings"`
			InstalledBindings      map[string]string `json:"installedBindings"`
			InputSlotSatisfactions map[string]struct {
				Kind              string `json:"kind"`
				InstalledSourceID string `json:"installedSourceId,omitempty"`
				Role              string `json:"role,omitempty"`
			} `json:"inputSlotSatisfactions"`
		} `json:"configuration"`
		Pins []struct {
			SemanticRole      string `json:"semanticRole"`
			InstalledSourceID string `json:"installedSourceId"`
		} `json:"pins"`
	} `json:"configuration,omitempty"`
}

// The response structs below mirror the camelCase JSON shapes pinned in
// .pm/active/opentofu/PREREQUISITE-CONTRACT.md §1. Only fields the provider
// consumes are modeled; unrecognized fields decode away harmlessly.

// ConstructCounts is the per-template construct tally returned by list/inspect. It
// mirrors the server constructCountsSchema (packages/core .../commands/templates.ts):
// the row-backed tallies plus the four VIRTUAL ontology-asset tallies (Functions,
// Actions, signal-engine activations, signal subscriptions) a package distributes. The
// virtual tallies are counts only — they name no descriptor and authorize nothing; a
// virtual asset is never a mutable child the provider reconciles.
type ConstructCounts struct {
	Dashboards                int `json:"dashboards"`
	Workflows                 int `json:"workflows"`
	Agents                    int `json:"agents"`
	GroupingAxes              int `json:"groupingAxes"`
	OntologyFunctions         int `json:"ontologyFunctions"`
	OntologyActions           int `json:"ontologyActions"`
	SignalEngineActivations   int `json:"signalEngineActivations"`
	SignalSubscriptions       int `json:"signalSubscriptions"`
	OntologyKinds             int `json:"ontologyKinds"`
	OntologyFields            int `json:"ontologyFields"`
	OntologyInterfaceBindings int `json:"ontologyInterfaceBindings"`
}

// Workspace is the read-model returned by every workspaces endpoint — POST
// /workspaces, GET /workspaces/:id, and GET /workspaces?ownerOrgId=&slug=. Like the
// rest of the platform API the read-model is camelCase on the JSON wire (the HCL
// attribute names the resource exposes stay snake_case via tfsdk tags). ownerOrgId
// carries the company id ("org" == the tenant-root company in this codebase).
// bootstrapBlueprintId may be omitted when a workspace was created with no
// blueprint; environment and region are omitted when unset. lifecycleState and
// defaultRegistryStatus are server-derived (no raw column). No field is a secret.
type Workspace struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Slug                  string `json:"slug"`
	OwnerOrgID            string `json:"ownerOrgId"`
	BootstrapBlueprintID  string `json:"bootstrapBlueprintId,omitempty"`
	Environment           string `json:"environment,omitempty"`
	Region                string `json:"region,omitempty"`
	LifecycleState        string `json:"lifecycleState"`
	DefaultRegistryStatus string `json:"defaultRegistryStatus"`
	CreatedAt             string `json:"createdAt"`
	UpdatedAt             string `json:"updatedAt"`
}

// CreateWorkspaceRequest is the body of POST /workspaces. Name, ownerOrgId, and
// bootstrapBlueprintId are required (no omitempty — they are always sent, so an
// empty value surfaces a server-side validation error rather than being dropped);
// slug, environment, and region are optional. ownerOrgId must equal the
// authenticated company. The struct doubles as the JSON body — the keys ARE the
// camelCase create contract.
type CreateWorkspaceRequest struct {
	Name                 string `json:"name"`
	Slug                 string `json:"slug,omitempty"`
	Environment          string `json:"environment,omitempty"`
	Region               string `json:"region,omitempty"`
	OwnerOrgID           string `json:"ownerOrgId"`
	BootstrapBlueprintID string `json:"bootstrapBlueprintId"`
}

// ConfigDescriptor is the redacted, SECRET-FREE projection of one server-owned
// provider/channel config source (a mailbox / connected account / webhook endpoint),
// returned by GET /config-descriptors and GET /config-descriptors/:id. Like the rest of
// the platform API it is camelCase on the JSON wire (the HCL attribute names the data
// sources expose stay snake_case via tfsdk tags). The credential-reference field is
// ExternalCredentialRefIds — reference IDS ONLY, never a secret. No field on this struct
// is a raw API key / OAuth token / SMTP password / private key / provider payload.
// Alias / Engine / VerifiedAt / ExpiresAt / StaleReason / CapabilityVersion are omitted
// by the server when unset.
type ConfigDescriptor struct {
	ID                       string   `json:"id"`
	Type                     string   `json:"type"`
	Alias                    string   `json:"alias,omitempty"`
	Label                    string   `json:"label"`
	ProviderType             string   `json:"providerType"`
	Engine                   string   `json:"engine,omitempty"`
	Status                   string   `json:"status"`
	Labels                   []string `json:"labels"`
	CapabilityFlags          []string `json:"capabilityFlags"`
	ExternalCredentialRefIds []string `json:"externalCredentialRefIds"`
	GeneratedAt              string   `json:"generatedAt"`
	VerifiedAt               string   `json:"verifiedAt,omitempty"`
	ExpiresAt                string   `json:"expiresAt,omitempty"`
	StaleReason              string   `json:"staleReason,omitempty"`
	CapabilityVersion        string   `json:"capabilityVersion,omitempty"`
}

// WorkspaceConfigBinding is the read-model returned by every binding endpoint — POST
// /workspace-config-bindings (upsert), GET /workspace-config-bindings (list), and GET
// /workspace-config-bindings/:alias (read by alias). It attaches one ConfigDescriptor
// REFERENCE to a workspace under a unique alias; it stores NO secret (only the
// descriptor reference id/type + alias/purpose/required-capabilities). Revision is
// bumped on every upsert of the same (workspace, alias). The camelCase json tags match
// the server contract.
type WorkspaceConfigBinding struct {
	ID                   string   `json:"id"`
	WorkspaceID          string   `json:"workspaceId"`
	DescriptorID         string   `json:"descriptorId"`
	DescriptorType       string   `json:"descriptorType"`
	Alias                string   `json:"alias"`
	Purpose              string   `json:"purpose"`
	RequiredCapabilities []string `json:"requiredCapabilities"`
	Revision             int      `json:"revision"`
	CreatedAt            string   `json:"createdAt"`
	UpdatedAt            string   `json:"updatedAt"`
}

// CreateWorkspaceConfigBindingRequest is the body of POST /workspace-config-bindings.
// The workspace and company are resolved server-side from auth context — they are NEVER
// sent in the body. DescriptorID, DescriptorType, Alias, and Purpose are required (no
// omitempty so an empty value surfaces a server-side validation error rather than being
// dropped); RequiredCapabilities is omitted when empty so the server applies its []
// default (a null would fail the array validation). The struct doubles as the JSON
// body — the keys ARE the camelCase upsert contract. It carries no secret.
type CreateWorkspaceConfigBindingRequest struct {
	DescriptorID         string   `json:"descriptorId"`
	DescriptorType       string   `json:"descriptorType"`
	Alias                string   `json:"alias"`
	Purpose              string   `json:"purpose"`
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty"`
}

// OperatorOverride is the read-model returned by every overrides endpoint — POST
// /overrides (upsert), GET /overrides/:id (read by id), and GET /overrides?... (resolve
// by installationId/resourceType/constructKey). It is an operator-owned patch over ONE
// package-installed child: it records the target installation, resource type, construct
// key, resolved resource id, scope, owning member, reason, and the typed patch, plus the
// server-bumped optimistic Revision. The Patch is a flat string→string map on the wire
// (the contract permits map[string]string). The camelCase json tags match the server
// contract. It carries no secret — only ids, a scope, a reason, and the patch the
// operator declared.
type OperatorOverride struct {
	ID                 string            `json:"id"`
	InstallationID     string            `json:"installationId"`
	ResourceType       string            `json:"resourceType"`
	ConstructKey       string            `json:"constructKey"`
	ResolvedResourceID string            `json:"resolvedResourceId"`
	Scope              string            `json:"scope"`
	OwnerMemberID      string            `json:"ownerMemberId"`
	Reason             string            `json:"reason"`
	Patch              map[string]string `json:"patch"`
	Revision           int               `json:"revision"`
	CreatedAt          string            `json:"createdAt"`
	UpdatedAt          string            `json:"updatedAt"`
}

// UpsertOperatorOverrideRequest is the body of POST /overrides. InstallationID,
// ResourceType, ConstructKey, ResolvedResourceID, Scope, OwnerMemberID, and Reason are
// required (no omitempty — an empty value surfaces a server-side validation error rather
// than being dropped). Patch is always sent (the typed operator patch). ExpectedRevision
// is the optimistic-concurrency token: a *int so an unset value (nil) is omitted and a
// stale value surfaces the server's 409. The struct doubles as the JSON body — the keys
// ARE the camelCase upsert contract. It carries no secret.
type UpsertOperatorOverrideRequest struct {
	InstallationID     string            `json:"installationId"`
	ResourceType       string            `json:"resourceType"`
	ConstructKey       string            `json:"constructKey"`
	ResolvedResourceID string            `json:"resolvedResourceId"`
	Scope              string            `json:"scope"`
	OwnerMemberID      string            `json:"ownerMemberId"`
	Reason             string            `json:"reason"`
	Patch              map[string]string `json:"patch"`
	ExpectedRevision   *int              `json:"expectedRevision,omitempty"`
}

// deleteOperatorOverrideBody is the body of DELETE /overrides/:id — an optional
// ExpectedRevision (the same optimistic-concurrency token as the upsert). A nil value is
// omitted (unconditional delete); a stale value surfaces the server's 409.
type deleteOperatorOverrideBody struct {
	ExpectedRevision *int `json:"expectedRevision,omitempty"`
}

// TemplateSummary is one entry of GET /templates.
type TemplateSummary struct {
	Key                       string          `json:"key"`
	Version                   string          `json:"version"`
	Name                      string          `json:"name"`
	Description               string          `json:"description,omitempty"`
	ConstructCounts           ConstructCounts `json:"constructCounts"`
	RequiredRoles             []string        `json:"requiredRoles"`
	RequiredPermissionBundles []string        `json:"requiredPermissionBundles"`
}

// TemplateList is the GET /templates response.
type TemplateList struct {
	Items []TemplateSummary `json:"items"`
}

// EntityRoleRequirement is one descriptor in a template's
// requirements.entityRoles object map (role name -> descriptor). It mirrors the
// public template contract: an optional human description and an optional
// `required` flag. Required is a *bool so an absent
// flag is distinguishable from an explicit false.
type EntityRoleRequirement struct {
	Description string `json:"description,omitempty"`
	Required    *bool  `json:"required,omitempty"`
}

// GroupingAxisValue is one allowed value of a grouping-axis requirement,
// mirroring groupingAxisValueSchema (value + optional human label).
type GroupingAxisValue struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
}

// GroupingAxisRequirement is one entry of requirements.groupingAxes — an OBJECT
// (axis + optional label + optional allowed values), NOT a bare string. It
// mirrors groupingAxisRequirementSchema.
type GroupingAxisRequirement struct {
	Axis      string              `json:"axis"`
	AxisLabel string              `json:"axisLabel,omitempty"`
	Values    []GroupingAxisValue `json:"values,omitempty"`
}

// TemplateRequirements is the requirements block of GET /templates/:key. Its
// shapes mirror the authoritative templateRequirementsSchema: entityRoles is an
// OBJECT MAP (role name -> descriptor), groupingAxes is an OBJECT ARRAY, and
// permissionBundles is a string array. Decoding these faithfully is what keeps a
// real server-shaped inspect response from failing to decode — the data sources
// populate required_roles / required_permission_bundles from the TOP-LEVEL
// requiredRoles / requiredPermissionBundles arrays (see applyInspection), not
// from this block, but the block must still decode without a type error.
type TemplateRequirements struct {
	EntityRoles       map[string]EntityRoleRequirement `json:"entityRoles,omitempty"`
	GroupingAxes      []GroupingAxisRequirement        `json:"groupingAxes,omitempty"`
	PermissionBundles []string                         `json:"permissionBundles,omitempty"`
	// The three setup/operation-stage families (products-dx spec 03). All six
	// requirement families survive the registered inspect contract; each is
	// omitempty so a package that declares none of them still decodes.
	DataPipelineSourceRequirements []DataPipelineSourceRequirement `json:"dataPipelineSourceRequirements,omitempty"`
	ProductIntegrationRequirements []ProductIntegrationRequirement `json:"productIntegrationRequirements,omitempty"`
	SidecarGates                   []string                        `json:"sidecarGates,omitempty"`
}

// DataPipelineSourceRequirement is one entry of requirements.dataPipelineSourceRequirements —
// a data-pipeline source ROLE the host workspace must bind (setup stage). Only the fields the
// provider reads are modeled; the adapter-capability/credential detail decodes away harmlessly.
// Required is a *bool so an absent flag is distinguishable from an explicit false.
type DataPipelineSourceRequirement struct {
	Key         string `json:"key"`
	DisplayName string `json:"displayName,omitempty"`
	Required    *bool  `json:"required,omitempty"`
}

// ProductIntegrationRequirement is one provider-neutral semantic integration role in
// requirements.productIntegrationRequirements. Capability references are exact immutable
// coordinates; the provider must never restore the retired provider-keyed connector requirement.
type ProductIntegrationRequirement struct {
	SemanticRole           string                   `json:"semanticRole"`
	DisplayName            string                   `json:"displayName"`
	RequiredCapabilityRefs []VersionedCapabilityRef `json:"requiredCapabilityRefs"`
	OptionalCapabilityRefs []VersionedCapabilityRef `json:"optionalCapabilityRefs"`
	Required               bool                     `json:"required"`
	DisplayOrder           int                      `json:"displayOrder"`
	SkipPolicy             string                   `json:"skipPolicy"`
	ProviderConstraint     string                   `json:"providerConstraint,omitempty"`
}

// VersionedCapabilityRef is the exact (id, version) capability coordinate nested in a
// ProductIntegrationRequirement.
type VersionedCapabilityRef struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// RemediationSubject is a stable, SAFE reference a remediation points at (products-dx spec 03).
// It is a neutral kind + a safe id — NEVER a secret, credential, or raw policy payload.
type RemediationSubject struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Remediation is the closed destination contract (products-dx spec 03). Surface is one of the
// eleven owning public-domain surfaces (ontology | groupings | governance | data_pipelines |
// integrations | channel_gateway | agents | apps | context_projections | workflows | products);
// Action is one of the nine typed verbs (open | bind | connect | grant | configure | activate |
// sync | replan | upgrade). A "similar" surface/action string is rejected server-side — the Go
// mirror decodes the exact closed vocabulary the wire union emits.
type Remediation struct {
	Surface string             `json:"surface"`
	Action  string             `json:"action"`
	Subject RemediationSubject `json:"subject"`
}

// RequirementDefinition is one normalized, staged requirement (products-dx spec 03). ID is
// `kind:key`; Kind is one of the six families (entity_role | grouping_axis | permission_bundle |
// data_pipeline_source | connector | sidecar_gate); Stage is install | setup | operation. Operation
// is present ONLY on an operation-stage requirement (a sidecar gate scoped to its op). There is NO
// evaluatorKey field — the internal evaluator key is never serialized onto the wire.
type RequirementDefinition struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Stage       string `json:"stage"`
	Required    bool   `json:"required"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Operation   string `json:"operation,omitempty"`
}

// TemplateDefaults is the optional defaults block of GET /templates/:key.
type TemplateDefaults struct {
	Bindings  map[string]string `json:"bindings,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
}

// TemplateInspection is the GET /templates/:key response. The bindings field is
// kept raw because its descriptor shape is consumed by a later data-source task;
// preserving it here avoids forcing a premature shape.
type TemplateInspection struct {
	Key                       string               `json:"key"`
	Version                   string               `json:"version"`
	Name                      string               `json:"name"`
	Description               string               `json:"description,omitempty"`
	Requirements              TemplateRequirements `json:"requirements"`
	Defaults                  *TemplateDefaults    `json:"defaults,omitempty"`
	Bindings                  json.RawMessage      `json:"bindings,omitempty"`
	ConstructCounts           ConstructCounts      `json:"constructCounts"`
	RequiredRoles             []string             `json:"requiredRoles"`
	RequiredPermissionBundles []string             `json:"requiredPermissionBundles"`
}

// ValidateBindingsResult is the POST /templates/validate-bindings response.
type ValidateBindingsResult struct {
	Ok               bool              `json:"ok"`
	MissingRoles     []string          `json:"missingRoles"`
	ResolvedBindings map[string]string `json:"resolvedBindings"`
}

// InstallResult is the POST /templates/install response.
type InstallResult struct {
	Success              bool   `json:"success"`
	InstallationID       string `json:"installationId"`
	Namespace            string `json:"namespace"`
	Status               string `json:"status"`
	CreatedResourceCount int    `json:"createdResourceCount"`
}

// InstalledTemplate is one entry of GET /templates/installed.
type InstalledTemplate struct {
	ID              string `json:"id"`
	TemplateKey     string `json:"templateKey"`
	TemplateVersion string `json:"templateVersion"`
	Namespace       string `json:"namespace"`
	Status          string `json:"status"`
	InstalledAt     string `json:"installedAt"`
}

// InstalledList is the GET /templates/installed response.
type InstalledList struct {
	Items []InstalledTemplate `json:"items"`
}

// CreatedResource is one provenance child row.
type CreatedResource struct {
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"`
	ConstructKey string `json:"constructKey,omitempty"`
}

// Provenance is the GET /templates/provenance/:installationId response.
type Provenance struct {
	ID               string            `json:"id"`
	TemplateKey      string            `json:"templateKey"`
	TemplateVersion  string            `json:"templateVersion"`
	Namespace        string            `json:"namespace"`
	Bindings         map[string]string `json:"bindings"`
	SourceHash       string            `json:"sourceHash"`
	CreatedResources []CreatedResource `json:"createdResources"`
	Status           string            `json:"status"`
}

// PlanEvidence is one per-resource drift evidence row of POST /templates/plan.
// Only the fields the provider reads to detect a drifted or missing mutable child
// are modeled — the temporal B/R/C/D hashes and the per-child current token decode
// away harmlessly (apply, a separate governed command, re-reads those tokens).
type PlanEvidence struct {
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"`
	ConstructKey string `json:"constructKey,omitempty"`
	Status       string `json:"status"`
}

// Plan is the POST /templates/plan response: the read-only temporal-evidence plan
// for a desired installation. It carries the overall drift status, the
// deterministic plan hash (the stable refresh fingerprint), the single safe
// recommended action, and the per-resource evidence the provider scans for a
// drifted/missing mutable child. It authorizes nothing — there is no idempotency
// key and no apply/commit verb in the shape.
type Plan struct {
	Status            string         `json:"status"`
	PlanHash          string         `json:"planHash"`
	RecommendedAction string         `json:"recommendedAction"`
	Evidence          []PlanEvidence `json:"evidence"`
}

// ResourceToken is one mutable child's compare-and-set token captured in an upgrade
// preview's stale guard. CurrentToken is kept RAW because the token is per-kind (a
// dashboard's updated_at is a string, a workflow_template's version is a number);
// the provider treats it opaquely and echoes the exact bytes back on apply.
type ResourceToken struct {
	ResourceType string          `json:"resourceType"`
	ResourceID   string          `json:"resourceId"`
	CurrentToken json.RawMessage `json:"currentToken"`
}

// StaleGuard is the compare-and-set evidence the upgrade preview emits and the
// apply must echo back VERBATIM. It is the install-level (plan hash, install
// updated_at, source hash) plus per-child token snapshot taken at preview time; the
// apply is rejected as stale if any of it moved between preview and apply. The
// provider never fabricates this — it carries exactly what the preview returned.
type StaleGuard struct {
	ExpectedPlanHash         string          `json:"expectedPlanHash"`
	ExpectedInstallUpdatedAt string          `json:"expectedInstallUpdatedAt,omitempty"`
	ExpectedSourceHash       string          `json:"expectedSourceHash,omitempty"`
	ExpectedResourceTokens   []ResourceToken `json:"expectedResourceTokens"`
}

// UpgradePreviewRequest is the input to UpgradePreview: the desired upgrade target
// (key + optional targetVersion/namespace/bindings), the same desired-install shape
// the plan endpoint accepts. WorkspaceID selects the workspace the preview is read in
// (empty ⇒ the provider default); it rides the canonical header, never the body, and
// fails closed on a token conflict.
type UpgradePreviewRequest struct {
	WorkspaceID   string
	Key           string
	TargetVersion string
	Namespace     string
	Bindings      map[string]string
}

// upgradePreviewBody is the JSON the upgrade-preview endpoint accepts: { key,
// targetVersion?, namespace?, bindings? }. The desired version rides the
// `targetVersion` key — the server's templates.upgradePreview request schema reads
// `targetVersion` (NOT `version`), so a `version` key would be silently dropped.
type upgradePreviewBody struct {
	Key           string            `json:"key"`
	TargetVersion string            `json:"targetVersion,omitempty"`
	Namespace     string            `json:"namespace,omitempty"`
	Bindings      map[string]string `json:"bindings,omitempty"`
}

// UpgradePreview is the POST /templates/upgrade-preview response: the read-shaped
// classification of an in-place upgrade. Disposition is the single safe verdict
// (apply | blocked | replan); only an "apply" disposition authorizes a subsequent
// upgrade-apply, and the apply must echo back StaleGuard exactly. It writes no row
// and carries no idempotency key.
type UpgradePreview struct {
	Disposition string `json:"disposition"`
	// Blockers is the server's STRING-enum blocker vocabulary
	// (desired_version_missing | required_binding_missing | not_installed |
	// missing_resource | local_drift) — every blocking condition reported, not an
	// object. The provider renders these codes straight into an operator diagnostic.
	Blockers         []string   `json:"blockers"`
	InstalledVersion string     `json:"installedVersion"`
	TargetVersion    string     `json:"targetVersion"`
	StaleGuard       StaleGuard `json:"staleGuard"`
	Plan             Plan       `json:"plan"`
}

// UpgradeApplyRequest is the input to UpgradeApply. WorkspaceID feeds the
// deterministic idempotency key (the workspace is NOT sent in the body — the server
// resolves it from the token's auth context); the Expected* fields are the EXACT
// stale-guard evidence the matching preview emitted, replayed for compare-and-set.
type UpgradeApplyRequest struct {
	WorkspaceID              string
	Key                      string
	TargetVersion            string
	Namespace                string
	Bindings                 map[string]string
	ExpectedPlanHash         string
	ExpectedInstallUpdatedAt string
	ExpectedSourceHash       string
	ExpectedResourceTokens   []ResourceToken
}

// upgradeApplyBody is the JSON the upgrade-apply endpoint accepts. The deterministic
// idempotencyKey rides BOTH this body and the Idempotency-Key header so a replay is
// unambiguous; the Expected* fields carry the preview's stale-guard for the
// server-side compare-and-set.
type upgradeApplyBody struct {
	Key                      string            `json:"key"`
	TargetVersion            string            `json:"targetVersion,omitempty"`
	Namespace                string            `json:"namespace,omitempty"`
	Bindings                 map[string]string `json:"bindings,omitempty"`
	IdempotencyKey           string            `json:"idempotencyKey"`
	ExpectedPlanHash         string            `json:"expectedPlanHash"`
	ExpectedInstallUpdatedAt string            `json:"expectedInstallUpdatedAt,omitempty"`
	ExpectedSourceHash       string            `json:"expectedSourceHash,omitempty"`
	ExpectedResourceTokens   []ResourceToken   `json:"expectedResourceTokens"`
}

// UpgradeApplyResource is one resource the apply touched (reported for evidence).
// Outcome is the server's per-resource verdict — `restamped` (a mutable child's
// source_version bumped on an applied upgrade) or `unchanged` (an evidence-only kind,
// or any resource on a non-applied terminal where nothing was written) — surfaced so
// an operator sees exactly what the apply did (or did not) touch.
type UpgradeApplyResource struct {
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"`
	ConstructKey string `json:"constructKey,omitempty"`
	Outcome      string `json:"outcome,omitempty"`
}

// UpgradeApply is the POST /templates/upgrade-apply response. Status is the single
// terminal (applied | requires_resolution | stale_plan | replan); a retry with the
// same idempotency key replays the same terminal. Only "applied" advances the
// installation — every other terminal made NO mutation and is surfaced as a typed
// diagnostic without retrying the write. Resolutions carries the server's STRING-enum
// resolution causes (local_drift | missing_resource | not_installed |
// desired_version_missing | required_binding_missing | binding_change) — non-empty
// ONLY on `requires_resolution`, so an operator sees WHY the apply refused.
type UpgradeApply struct {
	Status         string                 `json:"status"`
	AppliedVersion string                 `json:"appliedVersion,omitempty"`
	SourceHash     string                 `json:"sourceHash,omitempty"`
	PlanHash       string                 `json:"planHash"`
	Resolutions    []string               `json:"resolutions"`
	Resources      []UpgradeApplyResource `json:"resources"`
	Reason         string                 `json:"reason"`
}

// SidecarGate is the GET /sidecar-gates/:gateId response read-model. Status is one
// of "unavailable", "unsatisfied", "stale", or "satisfied". CheckedAt is the ISO
// 8601 timestamp of the last readiness probe. StaleReason is present when the gate
// is not "satisfied". CapabilityVersion is the version of the capability the gate is
// checking, when reported. BlockingOperations lists the operations the gate blocks
// when not satisfied. The camelCase json tags match the server contract.
type SidecarGate struct {
	GateID             string   `json:"gateId"`
	Status             string   `json:"status"`
	CheckedAt          string   `json:"checkedAt"`
	StaleReason        string   `json:"staleReason,omitempty"`
	CapabilityVersion  string   `json:"capabilityVersion,omitempty"`
	BlockingOperations []string `json:"blockingOperations"`
}

// ChildEvidenceItem is one child-resource evidence row of GET
// /templates/:installationId/child-evidence — read-only inspectability over a
// package-installed child without transferring ownership away from the package. It
// carries the child's provenance (ConstructKey + SourceVersion), the content hash
// that fingerprints it (SourceHash for a stamped child OR ConstructHash for a hashed
// construct — at most one is present, so both are omitempty), the OwnerTier the child
// belongs to (platform | workspace_blueprint | template_package | operator_override),
// its DriftStatus, and a Freshness timestamp. The camelCase json tags match the
// server contract.
type ChildEvidenceItem struct {
	ResourceType  string `json:"resourceType"`
	ResourceID    string `json:"resourceId"`
	ConstructKey  string `json:"constructKey"`
	SourceVersion string `json:"sourceVersion"`
	SourceHash    string `json:"sourceHash,omitempty"`
	ConstructHash string `json:"constructHash,omitempty"`
	OwnerTier     string `json:"ownerTier"`
	DriftStatus   string `json:"driftStatus"`
	Freshness     string `json:"freshness"`
}

// ChildEvidencePage is ONE page of GET /templates/:installationId/child-evidence: the
// evidence rows for this page, the opaque NextCursor to fetch the next page, whether
// more pages remain, and a digest over the full evidence set (a stable fingerprint of
// the installation's child evidence). The provider reads one page per data-source
// Read; the HCL caller cursor-walks to exhaustion via next_cursor. NextCursor is a
// *string so a JSON null (walk exhausted) is distinguishable from a present cursor —
// both null and "" map to a null next_cursor attribute. The camelCase json tags match
// the server contract.
type ChildEvidencePage struct {
	Items          []ChildEvidenceItem `json:"items"`
	NextCursor     *string             `json:"nextCursor"`
	HasMore        bool                `json:"hasMore"`
	EvidenceDigest string              `json:"evidenceDigest"`
}
