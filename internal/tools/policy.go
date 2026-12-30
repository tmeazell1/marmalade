package tools

import "fmt"

// Tier classifies the effect of a tool, matching the safety model in plan.md.
// The zero value is deliberately invalid so a tool must declare its tier.
type Tier int

const (
	// TierRead only observes service state.
	TierRead Tier = 1
	// TierAutoSafe is a narrow, verified, rate-limited write (Phase 3).
	TierAutoSafe Tier = 2
	// TierApprove changes state and needs explicit human approval (Phase 3).
	TierApprove Tier = 3
	// TierForbidden is never exposed, even if a model asks for it.
	TierForbidden Tier = 4
)

func (t Tier) valid() bool { return t >= TierRead && t <= TierForbidden }

func (t Tier) String() string {
	switch t {
	case TierRead:
		return "read"
	case TierAutoSafe:
		return "auto-safe"
	case TierApprove:
		return "approve"
	case TierForbidden:
		return "forbidden"
	}
	return "invalid"
}

// registered pairs a tool with its declared tier.
type registered struct {
	entry
	tier Tier
}

// permitted is the single policy decision for listing and executing tools.
// Phase 2 allows only TierRead; the ceiling is fixed at construction, so
// neither prompts nor tool results can raise it.
func (r *Registry) permitted(tool registered) bool {
	return tool.tier.valid() && tool.tier <= r.ceiling && tool.tier != TierForbidden
}

// TelemetryName bounds tool names used in diagnostic logs and metric labels.
func TelemetryName(name string) string {
	switch name {
	case "get_service_health", "get_download_queue", "get_failed_downloads",
		"get_missing_media", "get_disk_status", "compare_library_item",
		"get_indexer_status", "get_series_episodes", "get_jellyfin_episodes",
		"search_titles", "lookup_series_candidates", "get_season_episodes", "check_family_title":
		return name
	default:
		return "other"
	}
}

// add registers tools at a tier. It rejects missing or invalid tiers, empty
// names, and duplicates so a misdeclared tool cannot be silently exposed.
func (r *Registry) add(tier Tier, tools map[string]entry) error {
	if !tier.valid() {
		return fmt.Errorf("tools must declare a valid permission tier")
	}
	for name, tool := range tools {
		if name == "" || name != tool.definition.Name || tool.run == nil {
			return fmt.Errorf("invalid tool registration %q", name)
		}
		if _, exists := r.entries[name]; exists {
			return fmt.Errorf("duplicate tool %q", name)
		}
		r.entries[name] = registered{entry: tool, tier: tier}
	}
	return nil
}
