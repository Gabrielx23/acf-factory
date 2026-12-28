package acf

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var supersededTargetRe = regexp.MustCompile(`^Superseded by \[\[[A-Za-z0-9._-]+\]\]$`)

// ContractSpec is the parsed representation of acf/CONTRACT.md.
type ContractSpec struct {
	Schema            int          `json:"schema"`
	Versions          []string     `json:"versions"`
	ReadablePaths     []string     `json:"readable_paths"`
	LanguageStatuses  []string     `json:"language_statuses"`
	TermStatuses      []string     `json:"term_statuses"`
	DecisionStatuses  []string     `json:"decision_statuses"`
	DecisionPrefixes  []string     `json:"decision_prefixes"`
	ArchStatuses      []string     `json:"arch_statuses"`
	MOCStatuses       []string     `json:"moc_statuses"`
	WritableDecisions WritableRule `json:"writable_decisions"`
	WritableLanguage  WritableRule `json:"writable_language"`
}

// WritableRule constrains direct status flips permitted by the contract.
type WritableRule struct {
	Globs                 []string `json:"globs"`
	Fields                []string `json:"fields"`
	AllowedStatuses       []string `json:"allowed_statuses"`
	AllowedStatusPrefixes []string `json:"allowed_status_prefixes,omitempty"`
	TermStatusAllowed     []string `json:"term_status_allowed,omitempty"`
}

// ParseContract parses the fenced ```yaml block inside acf/CONTRACT.md.
func ParseContract(markdown string) (ContractSpec, error) {
	yamlBlock, ok := extractYAMLBlock(markdown)
	if !ok {
		return ContractSpec{}, fmt.Errorf("CONTRACT.md missing ```yaml machine-readable block")
	}
	var spec ContractSpec
	var section, subKey string
	for _, rawLine := range strings.Split(yamlBlock, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " "))
		if indent == 0 {
			k, v, hasColon := strings.Cut(trimmed, ":")
			if !hasColon {
				continue
			}
			section, subKey = strings.TrimSpace(k), ""
			val := strings.TrimSpace(v)
			if section == "contract_schema" && val != "" {
				n, err := strconv.Atoi(val)
				if err != nil {
					return ContractSpec{}, fmt.Errorf("invalid contract_schema %q", val)
				}
				spec.Schema = n
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			item = strings.Trim(item, `"'`)
			switch section {
			case "versions":
				spec.Versions = append(spec.Versions, item)
			case "readable_paths":
				spec.ReadablePaths = append(spec.ReadablePaths, item)
			case "writable_decisions":
				if subKey == "globs" {
					spec.WritableDecisions.Globs = append(spec.WritableDecisions.Globs, item)
				}
			case "writable_language":
				if subKey == "globs" {
					spec.WritableLanguage.Globs = append(spec.WritableLanguage.Globs, item)
				}
			}
			continue
		}
		k, v, hasColon := strings.Cut(trimmed, ":")
		if !hasColon {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if val == "" {
			subKey = key
			continue
		}
		list := parseInlineList(val)
		switch section {
		case "frontmatter_language":
			if key == "statuses" {
				spec.LanguageStatuses = list
			} else if key == "term_statuses" {
				spec.TermStatuses = list
			}
		case "frontmatter_decision":
			if key == "statuses" {
				spec.DecisionStatuses = list
			} else if key == "status_prefixes" {
				spec.DecisionPrefixes = list
			}
		case "frontmatter_architecture":
			if key == "statuses" {
				spec.ArchStatuses = list
			}
		case "frontmatter_moc":
			if key == "statuses" {
				spec.MOCStatuses = list
			}
		case "writable_decisions":
			switch key {
			case "fields":
				spec.WritableDecisions.Fields = list
			case "allowed_statuses":
				spec.WritableDecisions.AllowedStatuses = list
			case "allowed_status_prefixes":
				spec.WritableDecisions.AllowedStatusPrefixes = list
			}
		case "writable_language":
			switch key {
			case "fields":
				spec.WritableLanguage.Fields = list
			case "allowed_statuses":
				spec.WritableLanguage.AllowedStatuses = list
			case "term_status_allowed":
				spec.WritableLanguage.TermStatusAllowed = list
			}
		}
	}
	if spec.Schema <= 0 || len(spec.Versions) == 0 {
		return ContractSpec{}, fmt.Errorf("invalid CONTRACT.md: missing schema or versions")
	}
	return spec, nil
}

// EmbeddedContract parses the pinned contract bundled inside the factory.
func EmbeddedContract() (ContractSpec, error) {
	md, err := EmbeddedContractMarkdown()
	if err != nil {
		return ContractSpec{}, err
	}
	return ParseContract(md)
}

func (c ContractSpec) IsKnownVersion(ver string) bool {
	return slices.Contains(c.Versions, strings.TrimSpace(ver))
}

func (c ContractSpec) IsValidDecisionStatus(status string) bool {
	s := strings.TrimSpace(status)
	if strings.ContainsAny(s, "\r\n\x00\"") {
		return false
	}
	if slices.Contains(c.DecisionStatuses, s) {
		return true
	}
	for _, p := range c.DecisionPrefixes {
		if strings.HasPrefix(p, "Superseded by") {
			if supersededTargetRe.MatchString(s) {
				return true
			}
			continue
		}
		if strings.HasPrefix(s, p) && len(strings.TrimSpace(strings.TrimPrefix(s, p))) > 0 {
			return true
		}
	}
	return false
}

func (c ContractSpec) IsAllowedDecisionFlip(status string) bool {
	s := strings.TrimSpace(status)
	if strings.ContainsAny(s, "\r\n\x00\"") {
		return false
	}
	if slices.Contains(c.WritableDecisions.AllowedStatuses, s) {
		return true
	}
	for _, p := range c.WritableDecisions.AllowedStatusPrefixes {
		if strings.HasPrefix(p, "Superseded by") {
			if supersededTargetRe.MatchString(s) {
				return true
			}
			continue
		}
		if strings.HasPrefix(s, p) && len(strings.TrimSpace(strings.TrimPrefix(s, p))) > 0 {
			return true
		}
	}
	return false
}

func (c ContractSpec) IsAllowedLanguageStatus(status string) bool {
	return slices.Contains(c.LanguageStatuses, strings.TrimSpace(status))
}

func (c ContractSpec) IsAllowedLanguageFlip(status string) bool {
	return slices.Contains(c.WritableLanguage.AllowedStatuses, strings.TrimSpace(status))
}

func (c ContractSpec) IsAllowedArchStatus(status string) bool {
	return slices.Contains(c.ArchStatuses, strings.TrimSpace(status))
}

// CompareSemver compares dot-separated numeric versions (e.g. "0.2.5" vs "0.3.0").
func CompareSemver(a, b string) int {
	pa, okA := parseSemverParts(a)
	pb, okB := parseSemverParts(b)
	if !okA || !okB {
		return 1 // fail closed: treat unparseable version as newer/unknown
	}
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseSemverParts(v string) ([3]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	if v == "" {
		return [3]int{}, false
	}
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) > 3 {
		return [3]int{}, false
	}
	for i := 0; i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func extractYAMLBlock(md string) (string, bool) {
	lines := strings.Split(md, "\n")
	inBlock := false
	var out []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if !inBlock && t == "```yaml" {
			inBlock = true
			continue
		}
		if inBlock && t == "```" {
			return strings.Join(out, "\n"), true
		}
		if inBlock {
			out = append(out, l)
		}
	}
	return "", false
}

func parseInlineList(val string) []string {
	s := strings.TrimSpace(val)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		// Preserve trailing space for prefixes like "Superseded by " when unquoted.
		item := strings.TrimPrefix(p, " ")
		item = strings.Trim(item, `"'`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}
