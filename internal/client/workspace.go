package client

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// WorkspaceHeader is the SINGLE shared definition site for the canonical Merulan
// workspace selector header. Everything that needs the header literal — the client
// request path, every provider/client test, and the smoke harness's enforcement —
// references THIS const (or the bash script's one literal) so the "no ad hoc
// workspace header literal" enforcement (workspace_header_enforcement_test.go) has
// exactly one legitimate canonical-literal site to allow.
//
// `x-merulan-workspace-id` is the repo's source of truth
// (packages/utils/next-utils/src/auth/workspace-header.ts → ctx.auth.workspaceId).
// The api-server resolves the request workspace from the token's `workspace_id`
// claim WHEN PRESENT, falling back to this header (apps/api-server unified-auth:
// `claims.workspace_id ?? headerWorkspace ?? null`). An api-key-style token carries
// no workspace claim, so this header is what scopes the request; a token BOUND to a
// workspace makes the claim authoritative and the header is ignored — the conflict
// resolveEffectiveWorkspace fails closed on.
const WorkspaceHeader = "x-merulan-workspace-id"

// resolveEffectiveWorkspace returns the workspace the request must carry: the
// per-request override when set, else the provider default. It FAILS CLOSED when
// the effective workspace conflicts with the token's bound workspace, because the
// api-server would then IGNORE the header and silently operate on the token's
// workspace — a cross-workspace surprise. The returned value is sent on the
// `x-merulan-workspace-id` header AND feeds the deterministic idempotency key, so
// the key always matches the workspace the request actually targeted.
func (c *Client) resolveEffectiveWorkspace(requestWorkspace string) (string, error) {
	effective := requestWorkspace
	if effective == "" {
		effective = c.defaultWorkspaceID
	}
	if effective != "" && c.tokenWorkspaceID != "" && effective != c.tokenWorkspaceID {
		return "", &APIError{
			Kind:  KindValidation,
			Title: "Requested workspace is not servable by the configured token",
			Detail: fmt.Sprintf(
				"the configured token is bound to workspace %q, but this request targets workspace %q. "+
					"The Merulan API resolves the workspace from the token's workspace claim when present and "+
					"would IGNORE the requested workspace, silently operating on workspace %q. Use a token scoped "+
					"to workspace %q, or set the resource workspace_id / provider default_workspace_id to %q so the "+
					"request is honored.",
				c.tokenWorkspaceID, effective, c.tokenWorkspaceID, effective, c.tokenWorkspaceID,
			),
		}
	}
	return effective, nil
}

// EnsureWorkspaceServable reports whether a request targeting workspace can be
// honored by the configured token. It returns the same fail-closed conflict error
// resolveEffectiveWorkspace raises. The provider calls it as an explicit gate
// BEFORE an alt-form import lists installs, so a wrong-workspace import is rejected
// before ListInstalled can resolve an installation in the wrong workspace.
func (c *Client) EnsureWorkspaceServable(workspace string) error {
	_, err := c.resolveEffectiveWorkspace(workspace)
	return err
}

// TokenWorkspaceID returns the workspace the configured token is bound to (its
// decoded `workspace_id` claim), or "" when the token carries no such claim (an
// api-key-style token) or is not a decodable JWT.
func (c *Client) TokenWorkspaceID() string { return c.tokenWorkspaceID }

// parseTokenWorkspaceID best-effort decodes a JWT's `workspace_id` claim WITHOUT
// verifying the signature — the api-server verifies; the provider only reads the
// claim to detect a workspace conflict up front. A non-JWT/opaque token, an
// undecodable payload, or a payload with no `workspace_id` claim all yield "" (no
// bound workspace), so an api-key-style token is treated as header-authoritative.
func parseTokenWorkspaceID(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	// JWT payloads are base64url WITHOUT padding (RawURLEncoding); tolerate a padded
	// variant defensively.
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return ""
		}
	}
	var claims struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return claims.WorkspaceID
}
