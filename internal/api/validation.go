package api

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
)

// bodyLimit is the largest accepted request body: nothing here uploads files.
const bodyLimit = 1_000_000

func validation(message string) *apperr.Error {
	return apperr.BadRequest("VALIDATION", message)
}

// body is a parsed request body. Present is false when the request had no body at all
// (JavaScript's undefined); a JSON null is Present with a nil Value.
type body struct {
	Present bool
	Value   any
}

// readBody parses the body the way the original server did: JSON for application/json,
// a plain string for text/plain, nothing when there is no body, and 415 otherwise.
func readBody(r *http.Request) (body, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, bodyLimit+1))
	if err != nil {
		return body{}, validation("could not read the request body")
	}
	if len(raw) > bodyLimit {
		return body{}, apperr.New("VALIDATION", http.StatusRequestEntityTooLarge, "Request body is too large")
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		if len(raw) == 0 {
			return body{}, nil
		}
		return body{}, apperr.New("VALIDATION", http.StatusUnsupportedMediaType, "Unsupported Media Type")
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	}
	switch mediaType {
	case "application/json":
		if len(raw) == 0 {
			return body{}, validation("Body cannot be empty when content-type is set to 'application/json'")
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return body{}, validation("Body is not valid JSON but content-type is set to 'application/json'")
		}
		if hasForbiddenProto(v) {
			return body{}, validation("Object contains forbidden prototype property")
		}
		return body{Present: true, Value: v}, nil
	case "text/plain":
		return body{Present: true, Value: string(raw)}, nil
	default:
		return body{}, apperr.New("VALIDATION", http.StatusUnsupportedMediaType, "Unsupported Media Type")
	}
}

// hasForbiddenProto mirrors the prototype poisoning guard of the original JSON parser.
func hasForbiddenProto(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if k == "__proto__" {
				return true
			}
			if k == "constructor" {
				if m, ok := child.(map[string]any); ok {
					if _, ok := m["prototype"]; ok {
						return true
					}
				}
			}
			if hasForbiddenProto(child) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if hasForbiddenProto(child) {
				return true
			}
		}
	}
	return false
}

// asRecord requires a plain JSON object.
func asRecord(b body, where string) (map[string]any, error) {
	m, ok := b.Value.(map[string]any)
	if !b.Present || !ok {
		return nil, validation(where + " must be a JSON object")
	}
	return m, nil
}

// requireString reads a required non-blank string.
func requireString(obj map[string]any, key string) (string, error) {
	s, ok := obj[key].(string)
	if !ok || jsTrim(s) == "" {
		return "", validation(`"` + key + `" is required and must be a non-empty string`)
	}
	return s, nil
}

// optionalString reads an optional string; null counts as absent.
func optionalString(obj map[string]any, key string) (*string, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, validation(`"` + key + `" must be a string`)
	}
	return &s, nil
}

// optionalBoolean reads an optional boolean; null counts as absent.
func optionalBoolean(obj map[string]any, key string) (*bool, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, nil
	}
	b, ok := v.(bool)
	if !ok {
		return nil, validation(`"` + key + `" must be a boolean`)
	}
	return &b, nil
}

// optionalStringArray reads an optional list of strings; null counts as absent.
func optionalStringArray(obj map[string]any, key string) ([]string, bool, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, false, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false, validation(`"` + key + `" must be a list of strings`)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, false, validation(`"` + key + `" must be a list of strings`)
		}
		out = append(out, s)
	}
	return out, true, nil
}

// queryString returns the first value of a query parameter, or nil when absent.
func queryString(q url.Values, key string) *string {
	vs, ok := q[key]
	if !ok || len(vs) == 0 {
		return nil
	}
	return &vs[0]
}

// queryInt reads an integer with a default, parsing like JavaScript's Number() and
// truncating toward zero. A non-numeric value is a 400.
func queryInt(q url.Values, key string, fallback int64) (int64, error) {
	raw := queryString(q, key)
	if raw == nil {
		return fallback, nil
	}
	n, ok := jsNumber(*raw)
	if !ok || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, validation(`"` + key + `" must be numeric`)
	}
	n = math.Trunc(n)
	switch {
	case n >= math.MaxInt64:
		return math.MaxInt64, nil
	case n <= math.MinInt64:
		return math.MinInt64, nil
	}
	return int64(n), nil
}

// queryBool reads "true" or "1" as true, anything else as false, with a default.
func queryBool(q url.Values, key string, fallback bool) bool {
	raw := queryString(q, key)
	if raw == nil {
		return fallback
	}
	return *raw == "true" || *raw == "1"
}

var decimalRE = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// jsNumber parses a string like JavaScript's Number(): surrounding whitespace is
// ignored, "" is 0, 0x/0o/0b prefixes are accepted, and Infinity is valid (but not finite).
func jsNumber(s string) (float64, bool) {
	s = jsTrim(s)
	if s == "" {
		return 0, true
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			i, ok := new(big.Int).SetString(s[2:], base)
			if !ok || strings.ContainsAny(s[2:], "_+-") {
				return 0, false
			}
			f, _ := new(big.Float).SetInt(i).Float64()
			return f, true
		}
	}
	if !decimalRE.MatchString(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		var numErr *strconv.NumError
		if errors.As(err, &numErr) && errors.Is(numErr.Err, strconv.ErrRange) {
			return f, true
		}
		return 0, false
	}
	return f, true
}

// hasFtsTerms reports whether free text yields at least one full-text search term, by
// the same rule as the store's query builder: split on whitespace, drop trailing "*"
// and every double quote, and keep what is left.
func hasFtsTerms(input string) bool {
	for _, raw := range splitJSSpace(input) {
		core := strings.TrimRight(raw, "*")
		core = strings.ReplaceAll(core, `"`, "")
		if jsTrim(core) != "" {
			return true
		}
	}
	return false
}

func splitJSSpace(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		if isJSSpace(r) {
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// jsTrim removes leading and trailing whitespace as JavaScript's String.prototype.trim does.
func jsTrim(s string) string {
	start, end := 0, len(s)
	for start < end {
		r, size := utf8.DecodeRuneInString(s[start:])
		if !isJSSpace(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(s[start:end])
		if !isJSSpace(r) {
			break
		}
		end -= size
	}
	return s[start:end]
}

func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
