// Package client is a typed HTTP client for the Merulan template-marketplace
// API. The OpenTofu / Terraform provider is a client of this API, never a
// direct database client: every read and write goes over HTTP with a bearer
// token. This file holds the typed error model and the mapping from Merulan's
// HTTP status + JSON error envelope into provider diagnostics — with the auth
// token redacted so a secret can never reach state, logs, or a diagnostic.
package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// ErrorKind classifies a Merulan API failure so callers can branch without
// re-parsing the wire envelope. A single typed error (APIError) carries the
// kind rather than four near-identical structs.
type ErrorKind string

const (
	// KindAuth maps HTTP 401: the bearer token is missing, malformed, or expired,
	// so the api-server never authenticated the caller.
	KindAuth ErrorKind = "auth"
	// KindPermission maps HTTP 403: the token authenticated but the principal is
	// not authorized for the operation (a Cedar forbid or a boundary-auth denial).
	KindPermission ErrorKind = "permission"
	// KindNotFound maps HTTP 404 (e.g. an unknown template key or installation id,
	// or the blueprints WorkspaceNotFoundError surfaced as not-found).
	KindNotFound ErrorKind = "not_found"
	// KindValidation maps HTTP 400 / 422 (e.g. the blueprints MissingBindingError).
	KindValidation ErrorKind = "validation"
	// KindConflict maps HTTP 409 (e.g. the blueprints DuplicateInstallError —
	// the (workspace, template_key, namespace) install already exists).
	KindConflict ErrorKind = "conflict"
	// KindRateLimit maps HTTP 429: the api-server is rate-limiting this client.
	KindRateLimit ErrorKind = "rate_limit"
	// KindTransport maps every other failure: 5xx, an unexpected status, a body
	// that does not decode (including a 2xx that is not a {data:...} envelope), or
	// a connection-level error (the request never got a response). Writes are
	// NEVER auto-retried after a transport failure.
	KindTransport ErrorKind = "transport"
)

// APIError is the single typed error every client method returns on failure.
// It deliberately holds NO request material — no Authorization header, no token,
// no request body — so it cannot leak a secret when formatted or logged.
type APIError struct {
	Kind ErrorKind
	// StatusCode is the HTTP status, or 0 when the request never reached the
	// server (a connection-level transport failure).
	StatusCode int
	// Title is the short error title from the ProblemDetails envelope, if any.
	Title string
	// Detail is the human-readable explanation from the ProblemDetails envelope,
	// if any.
	Detail string
	// Reasons carries the RFC 7807 `cedarReasons` (the Cedar policy reasons a 403
	// forbid surfaces). They are policy identifiers, not secrets, and are folded
	// into the operator diagnostic for a permission error.
	Reasons []string
	// Quota is the masking-safe domain quota evidence emitted by generated
	// Merulan routes. It contains no usage, policy body, principal, or token.
	Quota *QuotaEvidence
}

type QuotaEvidence struct {
	Code                   string  `json:"code"`
	FeatureID              string  `json:"featureId"`
	QuotaKey               string  `json:"quotaKey"`
	Unit                   string  `json:"unit"`
	Limit                  float64 `json:"limit"`
	EffectiveEnvelopeID    string  `json:"effectiveEnvelopeId"`
	ManifestRevisionDigest string  `json:"manifestRevisionDigest,omitempty"`
}

func (e *APIError) Error() string {
	msg := e.Detail
	if msg == "" {
		msg = e.Title
	}
	if msg == "" {
		msg = string(e.Kind)
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("merulan API error (%s, HTTP %d): %s", e.Kind, e.StatusCode, msg)
	}
	return fmt.Sprintf("merulan API error (%s): %s", e.Kind, msg)
}

// Is lets callers discriminate with errors.Is(err, &APIError{Kind: KindNotFound}).
func (e *APIError) Is(target error) bool {
	var t *APIError
	if !errors.As(target, &t) {
		return false
	}
	return t.Kind == e.Kind
}

// asAPIError extracts an *APIError from an error chain.
func asAPIError(err error) (*APIError, bool) {
	var e *APIError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsAuth reports whether err is a Merulan authentication failure (HTTP 401).
func IsAuth(err error) bool { return kindOf(err) == KindAuth }

// IsPermission reports whether err is a Merulan authorization denial (HTTP 403).
func IsPermission(err error) bool { return kindOf(err) == KindPermission }

// IsRateLimit reports whether err is a Merulan rate-limit error (HTTP 429).
func IsRateLimit(err error) bool { return kindOf(err) == KindRateLimit }

// IsNotFound reports whether err is a Merulan not-found (HTTP 404).
func IsNotFound(err error) bool { return kindOf(err) == KindNotFound }

// IsValidation reports whether err is a Merulan validation error (HTTP 400/422).
func IsValidation(err error) bool { return kindOf(err) == KindValidation }

// IsConflict reports whether err is a Merulan conflict (HTTP 409).
func IsConflict(err error) bool { return kindOf(err) == KindConflict }

// IsTransport reports whether err is a transport / unexpected-status error.
func IsTransport(err error) bool { return kindOf(err) == KindTransport }

func kindOf(err error) ErrorKind {
	if e, ok := asAPIError(err); ok {
		return e.Kind
	}
	return ""
}

// kindForStatus maps an HTTP status to an ErrorKind so each operator-facing
// failure mode is distinct: 401 auth, 403 permission, 404 not-found, 409 conflict,
// 400/422 validation, 429 rate-limit, and everything else (notably 5xx) transport.
func kindForStatus(status int) ErrorKind {
	switch status {
	case 401:
		return KindAuth
	case 403:
		return KindPermission
	case 404:
		return KindNotFound
	case 409:
		return KindConflict
	case 400, 422:
		return KindValidation
	case 429:
		return KindRateLimit
	default:
		return KindTransport
	}
}

// problemDetails is the RFC 7807 envelope returned by the Merulan API:
// {type, title, status, detail, instance?, cedarReasons?}. cedarReasons
// accompanies an authorization refusal.
type problemDetails struct {
	Type         string         `json:"type"`
	Title        string         `json:"title"`
	Status       int            `json:"status"`
	Detail       string         `json:"detail"`
	Instance     string         `json:"instance"`
	CedarReasons []string       `json:"cedarReasons"`
	Quota        *QuotaEvidence `json:"quota"`
}

// apiErrorEnvelope is the alternate shape the api-server emits for a boundary-auth
// denial — {"error":{"code","message"}} (generate-routes.ts authorization_error)
// — and for a Cedar GovernanceError. The status still decides the kind; this only
// recovers a human-readable title/detail when the body is not ProblemDetails.
type apiErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Title   string `json:"title"`
		Message string `json:"message"`
	} `json:"error"`
}

// errorFromResponse builds an APIError from an HTTP status and (possibly empty)
// response body. The kind is decided by status (kindForStatus); the title/detail/
// reasons are pulled from whichever api-server JSON error shape the body matches.
// The body is a SERVER error payload and is never assumed to be secret-free — the
// diagnostic boundary (Client.Diagnostics) scrubs the token as a final guard.
func errorFromResponse(status int, body []byte) *APIError {
	title, detail, reasons, quota := parseEnvelope(body)
	if title == "" {
		title = fmt.Sprintf("Merulan API returned HTTP %d", status)
	}
	if detail == "" {
		detail = fmt.Sprintf("The Merulan API returned an unexpected error (HTTP %d).", status)
	}
	return &APIError{
		Kind:       kindForStatus(status),
		StatusCode: status,
		Title:      title,
		Detail:     detail,
		Reasons:    reasons,
		Quota:      quota,
	}
}

// parseEnvelope extracts (title, detail, cedarReasons) from either api-server error
// shape: the RFC 7807 ProblemDetails envelope first, then the {error:{…}} fallback.
func parseEnvelope(body []byte) (title, detail string, reasons []string, quota *QuotaEvidence) {
	if len(body) == 0 {
		return "", "", nil, nil
	}
	var pd problemDetails
	if err := json.Unmarshal(body, &pd); err == nil && (pd.Title != "" || pd.Detail != "") {
		return pd.Title, pd.Detail, pd.CedarReasons, pd.Quota
	}
	var env apiErrorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && (env.Error.Title != "" || env.Error.Message != "") {
		return env.Error.Title, env.Error.Message, nil, nil
	}
	return "", "", nil, nil
}

// transportError builds a connection-level (no-response) transport error. The
// underlying error is from net/http and carries the request URL but never the
// Authorization header, so no token is embedded.
func transportError(method, target string, cause error) *APIError {
	return &APIError{
		Kind:   KindTransport,
		Detail: fmt.Sprintf("could not reach the Merulan API (%s %s): %v", method, target, cause),
	}
}

// Diagnostics converts a client error into terraform diag.Diagnostics for the
// provider/resource/data-source boundary. As a final guard it scrubs the
// configured token from BOTH the summary and the detail, so even if some future
// code path or a misbehaving server echoed the secret into an error string, the
// token cannot surface in a diagnostic.
func (c *Client) Diagnostics(err error) diag.Diagnostics {
	var diags diag.Diagnostics
	if err == nil {
		return diags
	}
	summary, detail := describeError(err)
	diags.AddError(c.scrub(summary), c.scrub(detail))
	return diags
}

// WarningDiagnostics renders a client error as a token-scrubbed WARNING (not an
// error) diagnostic. It is for ADDITIVE, non-fatal steps — e.g. the drift
// augmentation on refresh, where the base provenance read already succeeded and a
// plan-endpoint failure should surface to the operator without failing the whole
// refresh. The scrub net mirrors Diagnostics so a secret can never reach a warning.
func (c *Client) WarningDiagnostics(err error) diag.Diagnostics {
	var diags diag.Diagnostics
	if err == nil {
		return diags
	}
	summary, detail := describeError(err)
	diags.AddWarning(c.scrub(summary), c.scrub(detail))
	return diags
}

// describeError renders an error into a (summary, detail) pair without any
// request secrets. For an APIError this is the envelope title + detail, augmented
// with the Cedar reasons (on a permission denial) and a per-kind operator hint so
// each failure mode — auth, permission, validation, conflict, not-found,
// rate-limit, transport — surfaces a DISTINCT, actionable diagnostic rather than a
// generic transport message. For anything else it is a generic summary plus the
// error string.
func describeError(err error) (summary, detail string) {
	e, ok := asAPIError(err)
	if !ok {
		return "Merulan API request failed", err.Error()
	}
	summary = e.Title
	if summary == "" {
		summary = "Merulan API request failed"
	}
	detail = e.Detail
	if detail == "" {
		detail = e.Error()
	}
	if len(e.Reasons) > 0 {
		detail += " Cedar policy reasons: " + strings.Join(e.Reasons, "; ") + "."
	}
	if q := e.Quota; q != nil {
		detail += fmt.Sprintf(
			" Quota evidence: code=%s featureId=%s quotaKey=%s unit=%s limit=%g effectiveEnvelopeId=%s",
			q.Code, q.FeatureID, q.QuotaKey, q.Unit, q.Limit, q.EffectiveEnvelopeID,
		)
		if q.ManifestRevisionDigest != "" {
			detail += " manifestRevisionDigest=" + q.ManifestRevisionDigest
		}
		detail += "."
	}
	if guidance := kindGuidance(e.Kind); guidance != "" {
		detail += " " + guidance
	}
	return summary, detail
}

// kindGuidance returns the operator-actionable hint appended to the diagnostic for
// each error kind. The auth/permission/rate-limit hints are what make those three
// (which a server might otherwise title generically) distinct and self-explaining;
// the validation/not-found/conflict kinds already carry a specific envelope detail
// and a resource-level diagnostic, so they add no hint here.
func kindGuidance(kind ErrorKind) string {
	switch kind {
	case KindAuth:
		return "The Merulan API rejected the credential (HTTP 401): the bearer token is missing, " +
			"malformed, or expired. Set a valid token via the MERULAN_TOKEN environment variable or the " +
			"provider `token` argument."
	case KindPermission:
		return "The Merulan API authenticated the token but denied this operation (HTTP 403): the " +
			"principal lacks permission for this template action. Grant the required permission in the " +
			"Merulan application, or use a token whose principal is authorized."
	case KindRateLimit:
		return "The Merulan API is rate-limiting this client (HTTP 429). Retry after a short delay and " +
			"reduce request parallelism."
	default:
		return ""
	}
}

// Scrub redacts the configured bearer token from an arbitrary string before it is
// placed in a diagnostic. It is for text built from a SUCCESS-response field (e.g.
// an upgrade preview blocker or apply reason) the resource surfaces to the operator:
// the client never puts the token into such a field, but — mirroring the error
// path's final guard — a misbehaving server that echoed the secret into a 2xx body
// must not be able to leak it into a diagnostic.
func (c *Client) Scrub(s string) string {
	return c.scrub(s)
}

// scrub removes the configured bearer token from a string. This is defense in
// depth: the client never places the token into an error to begin with.
func (c *Client) scrub(s string) string {
	if c.token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.token, "[REDACTED]")
}
