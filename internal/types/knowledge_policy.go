package types

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const retrievalPolicyMetadataKey = "retrieval_policy"

var isoDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

var policyTimezone = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}()

// KnowledgeRetrievalPolicy defines document-level retrieval governance rules
// synchronized from Knowledge Workbench review/policy publication.
type KnowledgeRetrievalPolicy struct {
	PolicyKey              string                 `json:"policy_key,omitempty"`
	VersionID              string                 `json:"version_id,omitempty"`
	SourceHash             string                 `json:"source_hash,omitempty"`
	Enabled                *bool                  `json:"enabled,omitempty"`
	EffectiveFrom          string                 `json:"effective_from,omitempty"`
	EffectiveUntil         string                 `json:"effective_until,omitempty"`
	Conditions             map[string]interface{} `json:"conditions,omitempty"`
	SupersedeSamePolicyKey bool                   `json:"supersede_same_policy_key,omitempty"`
	PolicyRevision         int64                  `json:"policy_revision,omitempty"`
	UpdatedAt              string                 `json:"updated_at,omitempty"`
	UpdatedBy              string                 `json:"updated_by,omitempty"`
}

// Validate checks date formats and half-open [effective_from, effective_until) ordering.
func (p *KnowledgeRetrievalPolicy) Validate() error {
	if p == nil {
		return nil
	}
	from := strings.TrimSpace(p.EffectiveFrom)
	until := strings.TrimSpace(p.EffectiveUntil)
	if from != "" {
		if !isoDatePattern.MatchString(from) {
			return fmt.Errorf("effective_from must be YYYY-MM-DD")
		}
		if _, err := time.Parse("2006-01-02", from); err != nil {
			return fmt.Errorf("invalid effective_from date: %w", err)
		}
	}
	if until != "" {
		if !isoDatePattern.MatchString(until) {
			return fmt.Errorf("effective_until must be YYYY-MM-DD")
		}
		if _, err := time.Parse("2006-01-02", until); err != nil {
			return fmt.Errorf("invalid effective_until date: %w", err)
		}
	}
	if from != "" && until != "" && until <= from {
		return fmt.Errorf("effective_until must be strictly after effective_from")
	}
	p.EffectiveFrom = from
	p.EffectiveUntil = until
	p.PolicyKey = strings.TrimSpace(p.PolicyKey)
	p.VersionID = strings.TrimSpace(p.VersionID)
	p.SourceHash = strings.TrimSpace(p.SourceHash)
	return nil
}

// WindowState evaluates the date window at `now` ("active", "scheduled", "expired", or "disabled").
func (p *KnowledgeRetrievalPolicy) WindowState(now time.Time) string {
	if p == nil {
		return "active"
	}
	if p.Enabled != nil && !*p.Enabled {
		return "disabled"
	}
	today := now.In(policyTimezone).Format("2006-01-02")
	if p.EffectiveFrom != "" && today < p.EffectiveFrom {
		return "scheduled"
	}
	if p.EffectiveUntil != "" && today >= p.EffectiveUntil {
		return "expired"
	}
	return "active"
}

// GetRetrievalPolicy extracts the persisted KnowledgeRetrievalPolicy from Knowledge.Metadata.
func (k *Knowledge) GetRetrievalPolicy() *KnowledgeRetrievalPolicy {
	if k == nil || len(k.Metadata) == 0 {
		return nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(k.Metadata, &root); err != nil || root == nil {
		return nil
	}
	raw, ok := root[retrievalPolicyMetadataKey]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var policy KnowledgeRetrievalPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return nil
	}
	return &policy
}

// SetRetrievalPolicy merges KnowledgeRetrievalPolicy into Knowledge.Metadata without clobbering sibling keys.
func (k *Knowledge) SetRetrievalPolicy(policy *KnowledgeRetrievalPolicy) error {
	if k == nil {
		return fmt.Errorf("knowledge is nil")
	}
	root := make(map[string]interface{})
	if len(k.Metadata) > 0 {
		_ = json.Unmarshal(k.Metadata, &root)
	}
	if policy == nil {
		delete(root, retrievalPolicyMetadataKey)
	} else {
		root[retrievalPolicyMetadataKey] = policy
	}
	encoded, err := json.Marshal(root)
	if err != nil {
		return err
	}
	k.Metadata = JSON(encoded)
	return nil
}

// IsRetrievableAt returns true iff the document is enabled, not in draft/deleting state,
// and currently within its active retrieval policy date window.
func (k *Knowledge) IsRetrievableAt(now time.Time) bool {
	if k == nil {
		return false
	}
	enableStatus := strings.ToLower(strings.TrimSpace(k.EnableStatus))
	if enableStatus == "disabled" {
		return false
	}
	parseStatus := strings.ToLower(strings.TrimSpace(k.ParseStatus))
	if parseStatus == ManualKnowledgeStatusDraft || parseStatus == ParseStatusDeleting {
		return false
	}
	if policy := k.GetRetrievalPolicy(); policy != nil {
		if policy.WindowState(now) != "active" {
			return false
		}
	}
	return true
}
