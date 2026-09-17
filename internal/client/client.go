package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultTimeout bounds every request. The provider does no retries, so the
	// timeout is the only ceiling on a hung call.
	defaultTimeout = 30 * time.Second

	// The canonical Merulan workspace selector header lives in workspace.go as the
	// single shared definition site (WorkspaceHeader); the per-request effective
	// workspace (resource override beats the provider default, fail-closed on a
	// token conflict) is resolved there too.

	// idempotencyHeader carries the deterministic write key. The server replays a
	// matching key or returns a typed conflict; the provider never auto-retries.
	idempotencyHeader = "Idempotency-Key"

	// maxBodyBytes caps how much of a response body we read (success or error)
	// so a misbehaving server cannot exhaust memory.
	maxBodyBytes = 4 << 20 // 4 MiB
)

// Config is the resolved provider configuration used to build a Client.
type Config struct {
	BaseURL            string
	Token              string
	DefaultWorkspaceID string
	// Timeout overrides the per-request timeout. Zero uses defaultTimeout.
	Timeout time.Duration
	// HTTPClient overrides the underlying client (tests inject one). When nil, a
	// client with the resolved timeout is built.
	HTTPClient *http.Client
}

// Client is the typed Merulan API client. The token is held in memory only — it
// is never serialized, never placed in an error, and never logged.
type Client struct {
	baseURL            *url.URL
	token              string
	defaultWorkspaceID string
	// tokenWorkspaceID is the workspace the bearer token is BOUND to, decoded from
	// its `workspace_id` JWT claim (or "" for an api-key-style/opaque token). When
	// set, the api-server resolves the workspace from this claim and ignores the
	// header, so a request targeting a different workspace fails closed.
	tokenWorkspaceID string
	httpClient       *http.Client
}

// New constructs a Client, validating the base URL (scheme + host). A malformed
// base URL is rejected up front rather than failing on the first request.
func New(cfg Config) (*Client, error) {
	base, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		httpClient = &http.Client{Timeout: timeout}
	}

	return &Client{
		baseURL:            base,
		token:              cfg.Token,
		defaultWorkspaceID: cfg.DefaultWorkspaceID,
		tokenWorkspaceID:   parseTokenWorkspaceID(cfg.Token),
		httpClient:         httpClient,
	}, nil
}

// validateBaseURL parses and checks that the base URL is an absolute http(s) URL
// with a host. Returns the parsed URL for reuse when building request URLs.
func validateBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, &APIError{Kind: KindValidation, Detail: fmt.Sprintf("base_url %q could not be parsed as a URL: %v", raw, err)}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, &APIError{Kind: KindValidation, Detail: fmt.Sprintf("base_url must use the http or https scheme, got %q", u.Scheme)}
	}
	if u.Host == "" {
		return nil, &APIError{Kind: KindValidation, Detail: fmt.Sprintf("base_url must include a host (for example https://api-v1.merulan.com/api/v1), got %q", raw)}
	}
	return u, nil
}

// BaseURL returns the configured base URL string (no secret).
func (c *Client) BaseURL() string { return c.baseURL.String() }

// DefaultWorkspaceID returns the configured default workspace id (no secret).
func (c *Client) DefaultWorkspaceID() string { return c.defaultWorkspaceID }

func (c *Client) ApplyWorkspaceDesign(ctx context.Context, req WorkspaceDesignApplyRequest, workspaceID string) (*WorkspaceDesignApplyResult, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out WorkspaceDesignApplyResult
	if err := c.do(ctx, http.MethodPost, []string{"workspace", "design", "apply"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ReadWorkspaceDesignAuthority(ctx context.Context, workspaceID string) (*WorkspaceDesignPolicy, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out WorkspaceDesignPolicy
	if err := c.do(ctx, http.MethodPost, []string{"workspace", "design", "authority", "read"}, struct{}{}, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AttestWorkspaceDesignAdoptionImport(ctx context.Context, installationID, workspaceID string) (string, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	var out struct {
		InstallationID string `json:"installationId"`
		Attestation    string `json:"attestation"`
	}
	if err := c.do(ctx, http.MethodPost, []string{"workspace", "design", "adoption", "import"}, map[string]string{"installationId": installationID}, nil, effective, &out); err != nil {
		return "", err
	}
	return out.Attestation, nil
}

func (c *Client) TransferWorkspaceDesignAuthority(ctx context.Context, req WorkspaceDesignAuthorityTransferRequest, workspaceID string) (*WorkspaceDesignAuthorityTransferResult, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out WorkspaceDesignAuthorityTransferResult
	if err := c.do(ctx, http.MethodPost, []string{"workspace", "design", "authority", "transfer"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) InspectInstalledProduct(ctx context.Context, installationID, workspaceID string) (*ProductInstalledInspection, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out ProductInstalledInspection
	if err := c.do(ctx, http.MethodPost, []string{"products", "installed", "inspect"}, map[string]string{"installationId": installationID}, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Reads (return decoded typed structs)
// ---------------------------------------------------------------------------

// ListTemplates calls GET /templates. The template catalog is company-scoped, not
// workspace-scoped (templates.list requires no workspace), so it rides the provider
// default workspace without a per-request override.
func (c *Client) ListTemplates(ctx context.Context) (*TemplateList, error) {
	var out TemplateList
	if err := c.do(ctx, http.MethodGet, []string{"templates"}, nil, nil, c.defaultWorkspaceID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// InspectTemplate calls GET /templates/:key. Like ListTemplates it is a catalog read
// (company-scoped), so it rides the provider default workspace.
func (c *Client) InspectTemplate(ctx context.Context, key string) (*TemplateInspection, error) {
	var out TemplateInspection
	if err := c.do(ctx, http.MethodGet, []string{"templates", key}, nil, nil, c.defaultWorkspaceID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ValidateBindingsRequest is the body of POST /templates/validate-bindings.
type ValidateBindingsRequest struct {
	Key      string            `json:"key"`
	Version  string            `json:"version,omitempty"`
	Bindings map[string]string `json:"bindings,omitempty"`
}

// ValidateBindings calls POST /templates/validate-bindings. It is a read-shaped
// check (no row is written) so it carries no idempotency key. It rides the provider
// default workspace.
func (c *Client) ValidateBindings(ctx context.Context, req ValidateBindingsRequest) (*ValidateBindingsResult, error) {
	var out ValidateBindingsResult
	if err := c.do(ctx, http.MethodPost, []string{"templates", "validate-bindings"}, req, nil, c.defaultWorkspaceID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListInstalled calls GET /templates/installed for the given workspace (empty ⇒ the
// provider default). The installed list is server-scoped to the resolved workspace,
// so the workspace passed here is what decides which installs are visible — the
// alt-form import lookup MUST pass its parsed workspace so it cannot match an install
// in the wrong workspace. A token conflict fails closed before any request is sent.
func (c *Client) ListInstalled(ctx context.Context, workspaceID string) (*InstalledList, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out InstalledList
	if err := c.do(ctx, http.MethodGet, []string{"templates", "installed"}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetProvenance calls GET /templates/provenance/:installationId scoped to the given
// workspace (empty ⇒ the provider default). The server filters provenance by
// company + workspace, so the workspace passed here decides whether the installation
// is visible at all — a sibling-workspace id reads as not-found. A token conflict
// fails closed before any request is sent.
func (c *Client) GetProvenance(ctx context.Context, workspaceID, installationID string) (*Provenance, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out Provenance
	if err := c.do(ctx, http.MethodGet, []string{"templates", "provenance", installationID}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlanRequest is the input to Plan: the desired installation to classify
// (key + optional version/namespace/bindings), the same desired-install shape the
// install and validate-bindings endpoints accept. WorkspaceID selects the workspace
// the plan is read in (empty ⇒ the provider default); it rides the canonical header,
// never the body, and fails closed on a token conflict.
type PlanRequest struct {
	WorkspaceID string
	Key         string
	Version     string
	Namespace   string
	Bindings    map[string]string
}

// planBody is the JSON the plan endpoint accepts: { key, version?, namespace?,
// bindings? }.
type planBody struct {
	Key       string            `json:"key"`
	Version   string            `json:"version,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Bindings  map[string]string `json:"bindings,omitempty"`
}

// Plan calls POST /templates/plan. Like ValidateBindings it is a read-shaped check
// (a plan is evidence, not authority — no row is written), so it carries NO
// idempotency key and is never auto-retried.
func (c *Client) Plan(ctx context.Context, req PlanRequest) (*Plan, error) {
	effective, err := c.resolveEffectiveWorkspace(req.WorkspaceID)
	if err != nil {
		return nil, err
	}
	body := planBody{
		Key:       req.Key,
		Version:   req.Version,
		Namespace: req.Namespace,
		Bindings:  req.Bindings,
	}
	var out Plan
	if err := c.do(ctx, http.MethodPost, []string{"templates", "plan"}, body, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Write (install) — deterministic idempotency key, NO automatic retry
// ---------------------------------------------------------------------------

// InstallRequest is the input to InstallTemplate. WorkspaceID and Operation feed
// the deterministic idempotency key; they are NOT sent in the request body
// (workspace comes from the token's auth context per the contract).
type InstallRequest struct {
	WorkspaceID string
	Operation   string // "create" | "update"; defaults to "create"
	Key         string
	Version     string
	Namespace   string
	Bindings    map[string]string
}

// installBody is the JSON the install endpoint accepts: { key, version?,
// namespace?, bindings? }. Workspace is resolved server-side from auth context.
type installBody struct {
	Key       string            `json:"key"`
	Version   string            `json:"version,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Bindings  map[string]string `json:"bindings,omitempty"`
}

// InstallTemplate calls POST /templates/install with a deterministic
// Idempotency-Key. On a transport failure the call returns the error WITHOUT
// retrying: the caller re-reads state and lets the API replay a matching key or
// return a typed conflict.
func (c *Client) InstallTemplate(ctx context.Context, req InstallRequest) (*InstallResult, error) {
	// The EFFECTIVE workspace (resource override beats the provider default, fail
	// closed on a token conflict) feeds BOTH the idempotency key and the request
	// header, so the dedup axis always matches the workspace the install targeted.
	workspace, err := c.resolveEffectiveWorkspace(req.WorkspaceID)
	if err != nil {
		return nil, err
	}
	operation := req.Operation
	if operation == "" {
		operation = "create"
	}

	headers := map[string]string{
		idempotencyHeader: DeterministicIdempotencyKey(operation, workspace, req.Key, req.Namespace),
	}
	body := installBody{
		Key:       req.Key,
		Version:   req.Version,
		Namespace: req.Namespace,
		Bindings:  req.Bindings,
	}

	var out InstallResult
	if err := c.do(ctx, http.MethodPost, []string{"templates", "install"}, body, headers, workspace, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpgradePreview calls POST /templates/upgrade-preview. Like Plan it is a
// read-shaped check (it emits compare-and-set evidence but writes no row), so it
// carries NO idempotency key and is never auto-retried. Its disposition decides
// whether a subsequent UpgradeApply may run.
func (c *Client) UpgradePreview(ctx context.Context, req UpgradePreviewRequest) (*UpgradePreview, error) {
	effective, err := c.resolveEffectiveWorkspace(req.WorkspaceID)
	if err != nil {
		return nil, err
	}
	body := upgradePreviewBody{
		Key:           req.Key,
		TargetVersion: req.TargetVersion,
		Namespace:     req.Namespace,
		Bindings:      req.Bindings,
	}
	var out UpgradePreview
	if err := c.do(ctx, http.MethodPost, []string{"templates", "upgrade-preview"}, body, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpgradeApply calls POST /templates/upgrade-apply with a deterministic
// Idempotency-Key derived from the install dedup axis under the "update" operation,
// carried on BOTH the header and the body. The same desired upgrade always produces
// the same key, so an operator-driven retry replays the same terminal. On a
// transport failure the call returns the error WITHOUT retrying: the caller
// re-plans and a fresh preview is taken before any further write.
func (c *Client) UpgradeApply(ctx context.Context, req UpgradeApplyRequest) (*UpgradeApply, error) {
	// As with InstallTemplate, the EFFECTIVE workspace feeds BOTH the idempotency
	// key and the header so a replay on the same desired upgrade is unambiguous.
	workspace, err := c.resolveEffectiveWorkspace(req.WorkspaceID)
	if err != nil {
		return nil, err
	}
	key := DeterministicIdempotencyKey("update", workspace, req.Key, req.Namespace)

	headers := map[string]string{idempotencyHeader: key}
	body := upgradeApplyBody{
		Key:                      req.Key,
		TargetVersion:            req.TargetVersion,
		Namespace:                req.Namespace,
		Bindings:                 req.Bindings,
		IdempotencyKey:           key,
		ExpectedPlanHash:         req.ExpectedPlanHash,
		ExpectedInstallUpdatedAt: req.ExpectedInstallUpdatedAt,
		ExpectedSourceHash:       req.ExpectedSourceHash,
		ExpectedResourceTokens:   req.ExpectedResourceTokens,
	}

	var out UpgradeApply
	if err := c.do(ctx, http.MethodPost, []string{"templates", "upgrade-apply"}, body, headers, workspace, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Workspaces — the merulan_workspace stack (create / read / resolve-by-org+slug)
// ---------------------------------------------------------------------------

// CreateWorkspace calls POST /workspaces, creating a Merulan workspace stack from a
// bootstrap blueprint. The workspace is created under the token's company
// (ownerOrgId must equal the authenticated company, or the server returns a typed
// validation error); the request is company-scoped — it rides the provider default
// workspace header (empty ⇒ none) since the workspace being created does not yet
// exist. No idempotency key is sent: the provider does no retries, and a re-apply
// that duplicates a workspace surfaces a typed conflict rather than a silent
// double-create. The request body IS the camelCase create contract.
func (c *Client) CreateWorkspace(ctx context.Context, req CreateWorkspaceRequest) (*Workspace, error) {
	effective, err := c.resolveEffectiveWorkspace("")
	if err != nil {
		return nil, err
	}
	var out Workspace
	if err := c.do(ctx, http.MethodPost, []string{"workspaces"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkspace calls GET /workspaces/:id, scoped to that workspace (the id rides the
// canonical workspace header as well as the path). The server filters by company, so
// an unknown or cross-company id reads as not-found. A token bound to a DIFFERENT
// workspace fails closed before the request is sent.
func (c *Client) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	effective, err := c.resolveEffectiveWorkspace(id)
	if err != nil {
		return nil, err
	}
	var out Workspace
	if err := c.do(ctx, http.MethodGet, []string{"workspaces", id}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveWorkspace calls GET /workspaces?ownerOrgId=&slug=, the import-by-org+slug
// lookup. It is company-scoped (it rides the provider default workspace header) since
// the workspace id is exactly what it resolves; the server filters by company + slug
// and fails closed (404) when nothing matches, so an unknown org/slug never imports.
func (c *Client) ResolveWorkspace(ctx context.Context, ownerOrgID, slug string) (*Workspace, error) {
	effective, err := c.resolveEffectiveWorkspace("")
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	query.Set("ownerOrgId", ownerOrgID)
	query.Set("slug", slug)
	var out Workspace
	if err := c.doQuery(ctx, http.MethodGet, []string{"workspaces"}, query, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSidecarGate calls GET /sidecar-gates/:gateID scoped to the given workspace
// (empty ⇒ the provider default). An optional packageInstallationID (non-empty)
// is sent as the packageInstallationId query parameter; an empty string omits it.
// A token conflict fails closed before the request is sent.
func (c *Client) GetSidecarGate(ctx context.Context, gateID, workspaceID string, packageInstallationID string) (*SidecarGate, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if packageInstallationID != "" {
		query.Set("packageInstallationId", packageInstallationID)
	}
	var out SidecarGate
	if err := c.doQuery(ctx, http.MethodGet, []string{"sidecar-gates", gateID}, query, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetChildEvidence calls GET /templates/:installationId/child-evidence, fetching ONE
// page of a package installation's child-resource evidence scoped to the given
// workspace (empty ⇒ the provider default). The installationId rides the path; the
// optional resourceType filter, pageSize (sent only when > 0), and cursor each ride
// the query string and are omitted when unset. The server filters by company +
// workspace, so a sibling-workspace installation reads as not-found. Evidence is
// read-only — the page carries no idempotency key and writes nothing. A token
// conflict fails closed before the request is sent. The HCL caller cursor-walks to
// exhaustion via the returned NextCursor.
func (c *Client) GetChildEvidence(ctx context.Context, installationID, workspaceID, resourceType string, pageSize int, cursor string) (*ChildEvidencePage, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if resourceType != "" {
		query.Set("resourceType", resourceType)
	}
	if pageSize > 0 {
		query.Set("pageSize", strconv.Itoa(pageSize))
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var out ChildEvidencePage
	if err := c.doQuery(ctx, http.MethodGet, []string{"templates", installationID, "child-evidence"}, query, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Config descriptors + workspace config bindings — the provider/channel config
// descriptor data sources + the merulan_workspace_config_binding resource. Both
// surfaces are SECRET-FREE: a descriptor carries only redacted references (ids), a
// binding carries only a descriptor reference + alias/purpose/required-capabilities.
// ---------------------------------------------------------------------------

// GetConfigDescriptor calls GET /config-descriptors/:id, scoped to the given workspace
// (empty ⇒ the provider default). The composite descriptor id (`<type>:<sourceId>`)
// rides the path with its ':' percent-encoded to %3A per the FIXED contract (see
// configDescriptorURL). The server filters by company + workspace, so an unknown or
// cross-workspace id reads as not-found; a malformed id also 404s. A token bound to a
// DIFFERENT workspace fails closed before the request is sent.
func (c *Client) GetConfigDescriptor(ctx context.Context, id, workspaceID string) (*ConfigDescriptor, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out ConfigDescriptor
	if err := c.doURL(ctx, http.MethodGet, c.configDescriptorURL(id), nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// configDescriptorURL builds the GET /config-descriptors/:id target URL with the
// composite id's ':' percent-encoded to %3A. The FIXED REST contract requires the ':'
// to be escaped, but url.URL.JoinPath and url.PathEscape both leave a ':' RAW (it is a
// valid path pchar per RFC 3986), so the ':' is replaced explicitly after PathEscape has
// handled every other reserved character. The result decodes back to the exact composite
// id on the server (Hono path-param decode), so the round-trip is lossless; a client test
// pins both that %3A is on the wire and that the decoded segment equals the input id.
func (c *Client) configDescriptorURL(id string) string {
	u := *c.baseURL // shallow copy; we only override the path fields
	basePath := strings.TrimRight(c.baseURL.Path, "/")
	rawBasePath := strings.TrimRight(c.baseURL.EscapedPath(), "/")
	escapedID := strings.ReplaceAll(url.PathEscape(id), ":", "%3A")
	u.Path = basePath + "/config-descriptors/" + id
	u.RawPath = rawBasePath + "/config-descriptors/" + escapedID
	return u.String()
}

// CreateWorkspaceConfigBinding calls POST /workspace-config-bindings, attaching a
// descriptor reference to the given workspace (empty ⇒ the provider default) under a
// unique alias. It is an idempotent server-side UPSERT on (workspace, alias) that bumps
// revision, so no idempotency key is sent — a re-apply (the resource Update path) simply
// re-posts and the server reconciles. The workspace/company are resolved server-side
// from auth context (NOT the body). A token conflict fails closed before the request is
// sent. The binding carries no secret.
func (c *Client) CreateWorkspaceConfigBinding(ctx context.Context, req CreateWorkspaceConfigBindingRequest, workspaceID string) (*WorkspaceConfigBinding, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out WorkspaceConfigBinding
	if err := c.do(ctx, http.MethodPost, []string{"workspace-config-bindings"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetWorkspaceConfigBinding calls GET /workspace-config-bindings/:alias, scoped to the
// given workspace (empty ⇒ the provider default). The alias is workspace-unique, so the
// read resolves at most one binding; an unbound alias reads as not-found (404). A token
// conflict fails closed before the request is sent.
func (c *Client) GetWorkspaceConfigBinding(ctx context.Context, alias, workspaceID string) (*WorkspaceConfigBinding, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out WorkspaceConfigBinding
	if err := c.do(ctx, http.MethodGet, []string{"workspace-config-bindings", alias}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Operator overrides — the merulan_<kind>_override resources (dashboard / workflow /
// agent / ontology_field). One operator-owned patch over a package-installed child,
// upserted on POST /overrides (revision bumps; a stale expectedRevision returns 409),
// read by id, resolved by (installationId, resourceType, constructKey) for import, and
// removed by DELETE. Every call rides the single canonical workspace header via
// resolveEffectiveWorkspace and fails closed on a token conflict. No secret is carried.
// ---------------------------------------------------------------------------

// UpsertOperatorOverride calls POST /overrides, creating or updating ONE operator
// override scoped to the given workspace (empty ⇒ the provider default). It is an
// idempotent server-side UPSERT keyed by (installationId, resourceType, constructKey)
// that bumps revision, so no idempotency key is sent — the resource Update path simply
// re-posts. When the request carries a stale ExpectedRevision the server returns a typed
// 409 conflict rather than overwriting a concurrently-bumped override (fail closed). A
// token conflict fails closed before the request is sent. The body IS the camelCase
// upsert contract.
func (c *Client) UpsertOperatorOverride(ctx context.Context, req UpsertOperatorOverrideRequest, workspaceID string) (*OperatorOverride, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out OperatorOverride
	if err := c.do(ctx, http.MethodPost, []string{"overrides"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetOperatorOverride calls GET /overrides/:id, scoped to the given workspace (empty ⇒
// the provider default). The server filters by company + workspace, so an unknown or
// cross-workspace id reads as not-found (404). A token conflict fails closed before the
// request is sent.
func (c *Client) GetOperatorOverride(ctx context.Context, id, workspaceID string) (*OperatorOverride, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out OperatorOverride
	if err := c.do(ctx, http.MethodGet, []string{"overrides", id}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveOperatorOverride calls GET /overrides?installationId=&resourceType=&constructKey=
// — the import-by-composite lookup — scoped to the given workspace (empty ⇒ the provider
// default). The (installationId, resourceType, constructKey) triple is the override's
// natural key, so the read resolves at most one override; nothing matching reads as
// not-found (404). It rides the shared request core via doQuery. A token conflict fails
// closed before the request is sent.
func (c *Client) ResolveOperatorOverride(ctx context.Context, installationID, resourceType, constructKey, workspaceID string) (*OperatorOverride, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	query.Set("installationId", installationID)
	query.Set("resourceType", resourceType)
	query.Set("constructKey", constructKey)
	var out OperatorOverride
	if err := c.doQuery(ctx, http.MethodGet, []string{"overrides"}, query, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteOperatorOverride calls DELETE /overrides/:id with an optional ExpectedRevision
// body, scoped to the given workspace (empty ⇒ the provider default). This is a REAL
// removal (unlike the typed-unsupported Delete on workspace/binding). A non-nil
// expectedRevision is the optimistic-concurrency token: a stale value surfaces the
// server's 409 (fail closed) rather than deleting an override another writer bumped. The
// response ({id, deleted:true}) is not decoded — the caller only needs success. A token
// conflict fails closed before the request is sent.
func (c *Client) DeleteOperatorOverride(ctx context.Context, id string, expectedRevision *int, workspaceID string) error {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return err
	}
	body := deleteOperatorOverrideBody{ExpectedRevision: expectedRevision}
	return c.do(ctx, http.MethodDelete, []string{"overrides", id}, body, nil, effective, nil)
}

// DeterministicIdempotencyKey derives a stable write key from the operation
// context plus the install dedup axis. The axis is exactly the server's
// (workspace, template_key, namespace) uniqueness key, so the same desired
// install always produces the same key and replays cleanly.
func DeterministicIdempotencyKey(operation, workspaceID, templateKey, namespace string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"templates.install",
		operation,
		workspaceID,
		templateKey,
		namespace,
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Request core — bearer auth, envelope mapping, no retry
// ---------------------------------------------------------------------------

// do performs one request against a path built from segments. It sets the bearer +
// workspace headers, marshals an optional JSON body, maps a non-2xx response to a
// typed error via the RFC 7807 ProblemDetails envelope, and decodes a 2xx body into
// out by unwrapping the generated SuccessEnvelope ({"data": <payload>}). It NEVER
// retries.
//
// effectiveWorkspace is the already-resolved per-request workspace (callers resolve
// it via resolveEffectiveWorkspace, which fails closed on a token conflict); it is
// sent verbatim on the canonical WorkspaceHeader when non-empty.
func (c *Client) do(ctx context.Context, method string, segments []string, body any, extraHeaders map[string]string, effectiveWorkspace string, out any) error {
	return c.doURL(ctx, method, c.baseURL.JoinPath(segments...).String(), body, extraHeaders, effectiveWorkspace, out)
}

// doQuery is do with URL query parameters. It is used only by the workspace
// resolve-by-org+slug import path (GET /workspaces?ownerOrgId=&slug=), the one
// endpoint the provider calls that selects by query string rather than a path
// segment. It shares the EXACT request core (bearer + canonical workspace header,
// envelope mapping, no retry) with do via doURL — there is no second request path.
func (c *Client) doQuery(ctx context.Context, method string, segments []string, query url.Values, body any, extraHeaders map[string]string, effectiveWorkspace string, out any) error {
	u := c.baseURL.JoinPath(segments...)
	u.RawQuery = query.Encode()
	return c.doURL(ctx, method, u.String(), body, extraHeaders, effectiveWorkspace, out)
}

// doURL is the shared request core for do and doQuery: it performs one request
// against an already-built target URL, sets the bearer + workspace headers, marshals
// an optional JSON body, maps a non-2xx response to a typed error, and unwraps the
// generated SuccessEnvelope into out. It NEVER retries.
func (c *Client) doURL(ctx context.Context, method, target string, body any, extraHeaders map[string]string, effectiveWorkspace string, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return &APIError{Kind: KindValidation, Detail: fmt.Sprintf("could not encode request body: %v", err)}
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return transportError(method, target, err)
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if effectiveWorkspace != "" {
		req.Header.Set(WorkspaceHeader, effectiveWorkspace)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Connection-level failure: no response was received. Do NOT retry.
		return transportError(method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errorFromResponse(resp.StatusCode, respBody)
	}

	if out == nil {
		return nil
	}

	// Every api-server success response wraps its payload in the generated
	// SuccessEnvelope: {"data": <payload>}. (GET endpoints that return a bare
	// JSON array instead use PaginatedSuccessEnvelope — {"data":[...],
	// "pagination":{…}} — but every templates response schema is a ZodObject,
	// e.g. {items:[…]}, so the templates surface only ever emits the plain
	// SuccessEnvelope. A single generic `data` unwrap therefore covers every
	// templates endpoint.) Unwrap `data` then decode it into out. A 2xx body that
	// is NOT a {data:...} envelope is a server contract violation, surfaced as a
	// transport/decode error rather than silently decoding into an empty struct —
	// the masking that a bare-payload fixture would otherwise hide.
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return &APIError{
			Kind:       KindTransport,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("could not decode the Merulan API success envelope: %v", err),
		}
	}
	if len(envelope.Data) == 0 {
		return &APIError{
			Kind:       KindTransport,
			StatusCode: resp.StatusCode,
			Detail:     `the Merulan API success response was not a {data:...} envelope (no top-level "data")`,
		}
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return &APIError{
			Kind:       KindTransport,
			StatusCode: resp.StatusCode,
			Detail:     fmt.Sprintf("could not decode the Merulan API response payload: %v", err),
		}
	}
	return nil
}
