package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type yamlLine struct {
	indent int
	text   string
}

func parseComposeYAML(raw []byte) (map[string]any, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errors.New("empty compose file")
	}
	if strings.HasPrefix(trimmed, "{") {
		return parseStrictComposeJSON(trimmed)
	}
	var lines []yamlLine
	for i, rawLine := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if strings.ContainsRune(rawLine, '\t') {
			return nil, fmt.Errorf("line %d: tabs not allowed in YAML", i+1)
		}
		cleaned := stripYAMLComment(rawLine)
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		s := strings.TrimSpace(cleaned)
		if s == "---" || s == "..." {
			continue
		}
		if strings.HasPrefix(s, "&") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "<<:") {
			return nil, fmt.Errorf("line %d: YAML anchors/aliases/merges are forbidden", i+1)
		}
		indent := len(cleaned) - len(strings.TrimLeft(cleaned, " "))
		lines = append(lines, yamlLine{indent: indent, text: s})
	}
	if len(lines) == 0 {
		return nil, errors.New("empty compose YAML")
	}
	val, next, err := parseYAMLBlock(lines, 0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if next != len(lines) {
		return nil, fmt.Errorf("unexpected trailing YAML at %q", lines[next].text)
	}
	m, ok := val.(map[string]any)
	if !ok {
		return nil, errors.New("compose root must be a mapping")
	}
	return m, nil
}

func parseYAMLBlock(lines []yamlLine, idx, indent int) (any, int, error) {
	if idx >= len(lines) || lines[idx].indent < indent {
		return nil, idx, nil
	}
	if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
		var seq []any
		for idx < len(lines) && lines[idx].indent == indent && (strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-") {
			rest := strings.TrimSpace(strings.TrimPrefix(lines[idx].text, "-"))
			idx++
			if rest == "" {
				if idx < len(lines) && lines[idx].indent > indent {
					sub, n, err := parseYAMLBlock(lines, idx, lines[idx].indent)
					if err != nil {
						return nil, 0, err
					}
					seq, idx = append(seq, sub), n
				} else {
					seq = append(seq, nil)
				}
				continue
			}
			if k, v, ok := splitYAMLKV(rest); ok {
				item := map[string]any{}
				if err := setYAMLKey(item, k, v, lines, &idx, indent+2); err != nil {
					return nil, 0, err
				}
				if idx < len(lines) && lines[idx].indent > indent {
					sub, n, err := parseYAMLBlock(lines, idx, lines[idx].indent)
					if err != nil {
						return nil, 0, err
					}
					sm, ok := sub.(map[string]any)
					if !ok {
						return nil, 0, errors.New("expected mapping for list item continuation")
					}
					for sk, sv := range sm {
						if _, dup := item[sk]; dup {
							return nil, 0, fmt.Errorf("duplicate key %q", sk)
						}
						item[sk] = sv
					}
					idx = n
				}
				seq = append(seq, item)
			} else {
				val, err := parseYAMLScalar(rest)
				if err != nil {
					return nil, 0, err
				}
				seq = append(seq, val)
			}
		}
		return seq, idx, nil
	}
	m := map[string]any{}
	for idx < len(lines) && lines[idx].indent == indent {
		if strings.HasPrefix(lines[idx].text, "- ") || lines[idx].text == "-" {
			break
		}
		k, v, ok := splitYAMLKV(lines[idx].text)
		if !ok {
			return nil, 0, fmt.Errorf("expected key: value at %q", lines[idx].text)
		}
		idx++
		if err := setYAMLKey(m, k, v, lines, &idx, indent); err != nil {
			return nil, 0, err
		}
	}
	return m, idx, nil
}

func setYAMLKey(m map[string]any, k, v string, lines []yamlLine, idx *int, parentIndent int) error {
	if k == "<<" {
		return errors.New("YAML merge key << is forbidden")
	}
	if _, dup := m[k]; dup {
		return fmt.Errorf("duplicate key %q", k)
	}
	if v == "" {
		if *idx < len(lines) && lines[*idx].indent > parentIndent {
			sub, n, err := parseYAMLBlock(lines, *idx, lines[*idx].indent)
			if err != nil {
				return err
			}
			m[k], *idx = sub, n
			return nil
		}
		m[k] = nil
		return nil
	}
	val, err := parseYAMLScalar(v)
	if err != nil {
		return err
	}
	m[k] = val
	return nil
}

func splitYAMLKV(s string) (string, string, bool) {
	inS, inD, depth := false, false, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if inD && i+1 < len(s) {
				i++
			}
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '[', '{':
			if !inS && !inD {
				depth++
			}
		case ']', '}':
			if !inS && !inD && depth > 0 {
				depth--
			}
		case ':':
			if !inS && !inD && depth == 0 && (i+1 == len(s) || s[i+1] == ' ') {
				k := unquoteYAML(strings.TrimSpace(s[:i]))
				if k == "" {
					return "", "", false
				}
				return k, strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return "", "", false
}

func parseYAMLScalar(s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" || s == "~" {
		return nil, nil
	}
	if strings.HasPrefix(s, "&") || strings.HasPrefix(s, "*") {
		return nil, fmt.Errorf("YAML anchor/alias %q is forbidden", s)
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts := splitYAMLInline(inner)
		out := make([]any, 0, len(parts))
		for _, p := range parts {
			v, err := parseYAMLScalar(p)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		out := map[string]any{}
		if inner == "" {
			return out, nil
		}
		for _, p := range splitYAMLInline(inner) {
			k, v, ok := splitYAMLKV(p)
			if !ok {
				return nil, fmt.Errorf("invalid inline mapping %q", p)
			}
			if k == "<<" {
				return nil, errors.New("YAML merge key << is forbidden")
			}
			if _, dup := out[k]; dup {
				return nil, fmt.Errorf("duplicate key %q", k)
			}
			val, err := parseYAMLScalar(v)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	}
	if (strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") && len(s) >= 2) ||
		(strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") && len(s) >= 2) {
		return unquoteYAML(s), nil
	}
	switch s {
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, nil
	}
	return s, nil
}

func unquoteYAML(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}

func splitYAMLInline(s string) []string {
	var out []string
	var cur strings.Builder
	inS, inD, depth := false, false, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && inD && i+1 < len(s) {
			cur.WriteByte(c)
			i++
			cur.WriteByte(s[i])
			continue
		}
		if c == '\'' && !inD {
			inS = !inS
		} else if c == '"' && !inS {
			inD = !inD
		} else if !inS && !inD {
			switch c {
			case '[', '{':
				depth++
			case ']', '}':
				if depth > 0 {
					depth--
				}
			case ',':
				if depth == 0 {
					out = append(out, cur.String())
					cur.Reset()
					continue
				}
			}
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func stripYAMLComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if inD && i+1 < len(s) {
				i++
			}
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '#':
			if !inS && !inD && (i == 0 || s[i-1] == ' ') {
				return s[:i]
			}
		}
	}
	return s
}

func parseStrictComposeJSON(raw string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	val, err := decodeJSONValue(dec)
	if err != nil {
		return nil, fmt.Errorf("invalid compose JSON: %v", err)
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("invalid compose JSON: trailing data")
	}
	m, ok := val.(map[string]any)
	if !ok || m == nil {
		return nil, errors.New("invalid compose JSON: root must be object")
	}
	return m, nil
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch d {
	case '{':
		m := map[string]any{}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := kTok.(string)
			if !ok {
				return nil, errors.New("expected string key")
			}
			if _, dup := m[k]; dup {
				return nil, fmt.Errorf("duplicate key %q", k)
			}
			v, err := decodeJSONValue(dec)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		if end, err := dec.Token(); err != nil || end != json.Delim('}') {
			return nil, errors.New("expected closing }")
		}
		return m, nil
	case '[':
		var arr []any
		for dec.More() {
			v, err := decodeJSONValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if end, err := dec.Token(); err != nil || end != json.Delim(']') {
			return nil, errors.New("expected closing ]")
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unexpected delimiter %v", d)
	}
}
