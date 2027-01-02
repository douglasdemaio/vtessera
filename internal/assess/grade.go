package assess

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// gradeJSON compares a subject's answer against an expected JSON object using
// deterministic code only.
//
// decimalFields names the leaf keys whose string values are decimal money or
// quantity strings; only those are normalised (trailing zeros in the fraction).
// Every other string must match exactly.
func gradeJSON(expected json.RawMessage, answer string, decimalFields map[string]bool) (Grade, error) {
	want, err := parseStrictJSON(string(expected))
	if err != nil {
		return Grade{}, fmt.Errorf("expected answer is not valid JSON: %w", err)
	}
	if want.kind != "object" {
		return Grade{}, fmt.Errorf("expected answer must be a JSON object")
	}

	unwrapped, fenced := unwrapOneCodeFence(answer)
	got, err := parseStrictJSON(unwrapped)
	if err != nil {
		return Grade{Outcome: "fail", FailedFields: []string{"$"}, CodeFence: fenced}, nil
	}
	if got.kind != "object" {
		return Grade{Outcome: "fail", FailedFields: []string{"$"}, CodeFence: fenced}, nil
	}

	var failed []string
	compareNodes(want, got, "$", decimalFields, &failed)
	if len(failed) > 0 {
		return Grade{Outcome: "fail", FailedFields: sortedFieldPaths(sortedUnique(failed)), CodeFence: fenced}, nil
	}
	return Grade{Outcome: "pass", CodeFence: fenced}, nil
}

// unwrapOneCodeFence accepts exactly one surrounding Markdown code fence with
// no surrounding prose. The optional language tag is ignored.
func unwrapOneCodeFence(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s, false
	}
	firstLine, rest, ok := strings.Cut(s, "\n")
	if !ok {
		return s, false
	}
	tag := strings.TrimSpace(strings.TrimPrefix(firstLine, "```"))
	if strings.ContainsAny(tag, " \t`") {
		return s, false
	}
	if !strings.HasSuffix(rest, "```") {
		return s, false
	}
	body := strings.TrimSuffix(rest, "```")
	// A closing fence must be on its own line, with only whitespace before it.
	line := body[strings.LastIndex(body, "\n")+1:]
	if strings.TrimSpace(line) != "" {
		return s, false
	}
	return strings.TrimSpace(body[:strings.LastIndex(body, "\n")+1]), true
}

// jsonNode is a minimal tree that lets us detect duplicate keys and report the
// exact field paths that failed, rather than collapsing everything to bool.
type jsonNode struct {
	kind string
	str  string
	obj  map[string]*jsonNode
	arr  []*jsonNode
	dup  string
}

func parseStrictJSON(s string) (*jsonNode, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	n, err := decodeNode(dec, "$")
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	if dup := findDuplicate(n, "$"); dup != "" {
		return nil, fmt.Errorf("duplicate key %q", dup)
	}
	return n, nil
}

func findDuplicate(n *jsonNode, path string) string {
	if n.dup != "" {
		return n.dup
	}
	for key, child := range n.obj {
		if dup := findDuplicate(child, path+"."+key); dup != "" {
			return dup
		}
	}
	for i, child := range n.arr {
		if dup := findDuplicate(child, path+"."+strconv.Itoa(i)); dup != "" {
			return dup
		}
	}
	return ""
}

func decodeNode(dec *json.Decoder, path string) (*jsonNode, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &jsonNode{kind: "object", obj: make(map[string]*jsonNode)}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("object key is not a string")
				}
				childPath := path + "." + key
				child, err := decodeNode(dec, childPath)
				if err != nil {
					return nil, err
				}
				if _, exists := n.obj[key]; exists && n.dup == "" {
					n.dup = childPath
				}
				n.obj[key] = child
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		case '[':
			n := &jsonNode{kind: "array"}
			for dec.More() {
				child, err := decodeNode(dec, path+"."+strconv.Itoa(len(n.arr)))
				if err != nil {
					return nil, err
				}
				n.arr = append(n.arr, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		}
		return nil, fmt.Errorf("unexpected delimiter %q", t)
	case string:
		return &jsonNode{kind: "string", str: t}, nil
	case json.Number:
		return &jsonNode{kind: "number", str: t.String()}, nil
	case bool:
		return &jsonNode{kind: "bool", str: strconv.FormatBool(t)}, nil
	case nil:
		return &jsonNode{kind: "null"}, nil
	default:
		return nil, fmt.Errorf("unexpected token %v", t)
	}
}

func compareNodes(want, got *jsonNode, path string, decimalFields map[string]bool, failed *[]string) {
	if want.kind != got.kind {
		*failed = append(*failed, path)
		return
	}
	switch want.kind {
	case "object":
		for key := range want.obj {
			if _, ok := got.obj[key]; !ok {
				*failed = append(*failed, path+"."+key)
			}
		}
		for key := range got.obj {
			if _, ok := want.obj[key]; !ok {
				*failed = append(*failed, path+"."+key)
			}
		}
		for key, w := range want.obj {
			if g, ok := got.obj[key]; ok {
				compareNodes(w, g, path+"."+key, decimalFields, failed)
			}
		}
	case "array":
		if len(want.arr) != len(got.arr) {
			*failed = append(*failed, path+".length")
		}
		for i := 0; i < len(want.arr) && i < len(got.arr); i++ {
			compareNodes(want.arr[i], got.arr[i], path+"."+strconv.Itoa(i), decimalFields, failed)
		}
	case "string":
		leaf := path[strings.LastIndex(path, ".")+1:]
		if decimalFields[leaf] {
			if normaliseDecimal(want.str) != normaliseDecimal(got.str) || normaliseDecimal(want.str) == "" {
				*failed = append(*failed, path)
			}
			return
		}
		if want.str != got.str {
			*failed = append(*failed, path)
		}
	default:
		if want.str != got.str {
			*failed = append(*failed, path)
		}
	}
}

// normaliseDecimal trims trailing zeros in the fractional part only, and
// rejects anything that is not a plain unsigned decimal string. Leading zeros,
// signs, thousands separators and currency symbols are never normalised away.
func normaliseDecimal(s string) string {
	if s == "" {
		return ""
	}
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" || !allDigits(intPart) {
		return ""
	}
	if hasFrac {
		if fracPart == "" || !allDigits(fracPart) {
			return ""
		}
		fracPart = strings.TrimRight(fracPart, "0")
		if fracPart != "" {
			return intPart + "." + fracPart
		}
	}
	return intPart
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// fieldSet builds a lookup from a list of field names.
func fieldSet(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

func sortedFieldPaths(paths []string) []string {
	sort.Strings(paths)
	return paths
}
