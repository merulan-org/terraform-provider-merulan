package client

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
)

// Quality & Measurement configuration: the four command edges
// merulan_quality_resource reaches. The client holds no model of the five
// configuration kinds — a draft's body travels as opaque JSON and is parsed by
// the one configuration authority behind quality.configuration.plan, so a field
// added to a Constraint reaches HCL with no edit here.

// QualityConfigurationRevision is one committed configuration revision as the
// authority reports it. Resource is the stored resource: the author's body plus
// the identity fields the authority stamps onto it (id, revision, workspaceId,
// displayName, provenance).
type QualityConfigurationRevision struct {
	Kind          string         `json:"kind"`
	ResourceID    string         `json:"resourceId"`
	Revision      int            `json:"revision"`
	WorkspaceID   string         `json:"workspaceId"`
	Lifecycle     string         `json:"lifecycle"`
	Resource      map[string]any `json:"resource"`
	ContentDigest string         `json:"contentDigest"`
}

// QualityConfigurationDraft is the author's declaration of one resource.
type QualityConfigurationDraft struct {
	Kind        string          `json:"kind"`
	ResourceID  string          `json:"resourceId"`
	DisplayName string          `json:"displayName"`
	Body        json.RawMessage `json:"body"`
}

// QualityConfigurationPlan is the authority's plan. Raw is kept byte-for-byte
// because apply parses the plan strictly: decoding it into a partial struct and
// re-encoding it would drop every field this client does not model and turn
// each apply into a validation refusal.
type QualityConfigurationPlan struct {
	Raw              json.RawMessage
	PlanDigest       string
	ExpectedRevision int
}

// GetQualityConfiguration reads the published head. Absence is a result, not an
// error: the operation answers {status:"absent"} alike for a resource that never
// existed and for one in another workspace, and so does this method (nil, nil).
func (c *Client) GetQualityConfiguration(ctx context.Context, kind, resourceID, workspaceID string) (*QualityConfigurationRevision, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	var out struct {
		Status   string                        `json:"status"`
		Revision *QualityConfigurationRevision `json:"revision,omitempty"`
	}
	if err := c.do(ctx, http.MethodGet, []string{"quality", "configuration", kind, resourceID}, nil, nil, effective, &out); err != nil {
		return nil, err
	}
	switch out.Status {
	case "absent":
		return nil, nil
	case "found":
		if out.Revision == nil {
			return nil, &APIError{Kind: KindValidation, Detail: "quality.configuration.get answered found without a revision"}
		}
		return out.Revision, nil
	default:
		return nil, &APIError{Kind: KindValidation, Detail: "quality.configuration.get answered an unknown status " + strconv.Quote(out.Status)}
	}
}

// PlanQualityConfiguration asks the authority what the draft would become
// against expectedRevision (zero: "I believe no head exists"). It commits nothing.
func (c *Client) PlanQualityConfiguration(ctx context.Context, draft QualityConfigurationDraft, expectedRevision int, workspaceID string) (*QualityConfigurationPlan, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	req := struct {
		Draft            QualityConfigurationDraft `json:"draft"`
		ExpectedRevision int                       `json:"expectedRevision"`
	}{Draft: draft, ExpectedRevision: expectedRevision}
	var out struct {
		Plan json.RawMessage `json:"plan"`
	}
	if err := c.do(ctx, http.MethodPost, []string{"quality", "configuration", "plans"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	var head struct {
		PlanDigest       string `json:"planDigest"`
		ExpectedRevision int    `json:"expectedRevision"`
	}
	if err := json.Unmarshal(out.Plan, &head); err != nil || head.PlanDigest == "" {
		return nil, &APIError{Kind: KindValidation, Detail: "quality.configuration.plan answered without a plan digest"}
	}
	return &QualityConfigurationPlan{Raw: out.Plan, PlanDigest: head.PlanDigest, ExpectedRevision: head.ExpectedRevision}, nil
}

// ApplyQualityConfiguration commits a plan exactly as the authority computed
// it. The idempotency key is derived from the plan digest, so a retried apply of
// the same plan replays the committed revision instead of committing twice, and
// no other plan can ever reuse it.
func (c *Client) ApplyQualityConfiguration(ctx context.Context, plan *QualityConfigurationPlan, workspaceID string) (*QualityConfigurationRevision, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	req := struct {
		Plan               json.RawMessage `json:"plan"`
		ExpectedPlanDigest string          `json:"expectedPlanDigest"`
		IdempotencyKey     string          `json:"idempotencyKey"`
	}{Plan: plan.Raw, ExpectedPlanDigest: plan.PlanDigest, IdempotencyKey: "opentofu-apply:" + plan.PlanDigest}
	var out struct {
		Revision QualityConfigurationRevision `json:"revision"`
	}
	if err := c.do(ctx, http.MethodPost, []string{"quality", "configuration", "revisions"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out.Revision, nil
}

// DeactivateQualityConfiguration writes an inactive successor of the head at
// expectedRevision. It never removes history: every Constraint Run that pinned
// an earlier revision stays explainable. The key is a function of the fenced
// revision, so a retried destroy replays rather than deactivating twice.
func (c *Client) DeactivateQualityConfiguration(ctx context.Context, kind, resourceID string, expectedRevision int, workspaceID string) (*QualityConfigurationRevision, error) {
	effective, err := c.resolveEffectiveWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	req := struct {
		Kind             string `json:"kind"`
		ResourceID       string `json:"resourceId"`
		ExpectedRevision int    `json:"expectedRevision"`
		IdempotencyKey   string `json:"idempotencyKey"`
	}{
		Kind:             kind,
		ResourceID:       resourceID,
		ExpectedRevision: expectedRevision,
		IdempotencyKey:   "opentofu-deactivate:" + kind + "/" + resourceID + "@r" + strconv.Itoa(expectedRevision),
	}
	var out struct {
		Revision QualityConfigurationRevision `json:"revision"`
	}
	if err := c.do(ctx, http.MethodPost, []string{"quality", "configuration", "deactivations"}, req, nil, effective, &out); err != nil {
		return nil, err
	}
	return &out.Revision, nil
}
