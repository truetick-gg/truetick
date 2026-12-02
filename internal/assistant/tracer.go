package assistant

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A number with an optional thousands separator and decimals: 2,871 / 1.2 / 205.
var numRe = regexp.MustCompile(`\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d+(?:\.\d+)?`)

// UUID shape: 8-4-4-4-12 hex digits
var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func normNum(s string) string { return strings.ReplaceAll(s, ",", "") }

// isSkippableID reports whether the string is a timestamp, UUID, or hex/base64-ish id
// that should not contribute numbers.
func isSkippableID(s string) bool {
	// Try RFC3339 or RFC3339Nano timestamps
	if _, err := time.Parse(time.RFC3339, s); err == nil {
		return true
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return true
	}
	// Try UUID shape (8-4-4-4-12 hex)
	if uuidRe.MatchString(strings.ToLower(s)) {
		return true
	}
	// Pure hex/base64-ish id: contains both letters and digits, no spaces, length >= 16.
	// A dot never appears in such an id but always in a file name or a version
	// ("LuckPerms-Bukkit-5.5.71.jar"), whose numbers the answer does repeat.
	if len(s) >= 16 && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '.' }) == -1 {
		hasLetter := false
		hasDigit := false
		for _, r := range s {
			if unicode.IsLetter(r) {
				hasLetter = true
			}
			if unicode.IsDigit(r) {
				hasDigit = true
			}
		}
		if hasLetter && hasDigit {
			return true
		}
	}
	return false
}

// extractSourceNumbers extracts numbers from a source string.
// If the source is valid JSON, walks the structure extractively (numeric leaves,
// non-skippable string leaves). Otherwise, uses regex on the raw text.
func extractSourceNumbers(src string) []string {
	var srcNums []string

	// Try to unmarshal as JSON
	var data any
	err := json.Unmarshal([]byte(src), &data)
	if err == nil {
		// Valid JSON: walk it
		walkJSONNumbers(data, &srcNums)
	} else {
		// Not JSON: use regex on raw text
		for _, n := range numRe.FindAllString(src, -1) {
			srcNums = append(srcNums, normNum(n))
		}
	}

	return srcNums
}

// walkJSONNumbers recursively walks a JSON value and extracts numbers.
func walkJSONNumbers(v any, nums *[]string) {
	switch val := v.(type) {
	case json.Number:
		// Numeric leaf from UseNumber
		*nums = append(*nums, val.String())
	case float64:
		// Numeric leaf
		*nums = append(*nums, strconv.FormatFloat(val, 'f', -1, 64))
	case string:
		// String leaf: only extract if not a skippable id
		if !isSkippableID(val) {
			for _, n := range numRe.FindAllString(val, -1) {
				*nums = append(*nums, normNum(n))
			}
		}
	case map[string]any:
		// Object: walk values (not keys)
		for _, v := range val {
			walkJSONNumbers(v, nums)
		}
	case []any:
		// Array: walk elements
		for _, elem := range val {
			walkJSONNumbers(elem, nums)
		}
	}
}

// UntracedNumbers: every number in answer that no source contains, exactly or
// as a rounding of a more precise source number. A flag, not a block: "5
// minutes" in prose is legitimate (spec §8). Order of appearance, deduplicated.
func UntracedNumbers(answer string, sources []string) []string {
	var srcNums []string
	for _, s := range sources {
		srcNums = append(srcNums, extractSourceNumbers(s)...)
	}

	seen := map[string]bool{}
	var out []string
	for _, loc := range numRe.FindAllStringIndex(answer, -1) {
		n := normNum(answer[loc[0]:loc[1]])
		if seen[n] {
			continue
		}
		seen[n] = true
		sized := sizeUnitRe.MatchString(answer[loc[1]:])
		if !traced(n, srcNums) && !(sized && tracedAsSize(n, srcNums)) {
			out = append(out, n)
		}
	}
	return out
}

// sizeUnitRe: a data-size unit right after a number in the answer — "14.5 MB",
// "2GiB". Only then may the number be a unit conversion of a tool's count.
var sizeUnitRe = regexp.MustCompile(`^ ?(?i:[kmgt]i?b)\b`)

// tracedAsSize reports whether n is a tool number scaled down by 1000^p or
// 1024^p (p = 1..4) and rounded to n's precision: bytes shown as MB, MB as GB.
// Answers mix decimal and binary units freely, so both bases are accepted for
// any unit. A sum of several tool numbers still does not trace — it was never
// measured as one.
func tracedAsSize(n string, src []string) bool {
	decimals := 0
	if i := strings.IndexByte(n, '.'); i >= 0 {
		decimals = len(n) - i - 1
	}
	want, err := strconv.ParseFloat(n, 64)
	if err != nil || want <= 0 {
		return false
	}
	target := strconv.FormatFloat(want, 'f', decimals, 64)
	for _, s := range src {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v <= 0 {
			continue
		}
		for _, base := range []float64{1000, 1024} {
			scaled := v
			for p := 1; p <= 4; p++ {
				scaled /= base
				if strconv.FormatFloat(scaled, 'f', decimals, 64) == target {
					return true
				}
			}
		}
	}
	return false
}

func traced(n string, src []string) bool {
	decimals := 0
	if i := strings.IndexByte(n, '.'); i >= 0 {
		decimals = len(n) - i - 1
	}
	want, err := strconv.ParseFloat(n, 64)
	if err != nil {
		return false
	}
	for _, s := range src {
		if s == n {
			return true
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			continue
		}
		if strconv.FormatFloat(v, 'f', decimals, 64) == strconv.FormatFloat(want, 'f', decimals, 64) && strings.Contains(s, ".") {
			return true
		}
	}
	return false
}
