package conflict

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func canonical(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(norm.NFKC.String(s)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

var numericUnit = regexp.MustCompile(`(?i)[0-9]+(?:\.[0-9]+)?\s*(%|天|日|小时|分钟|元|次|年|days?\b|hours?\b|kg\b|mm\b)`)
var entityCode = regexp.MustCompile(`(?i)\b[a-z]{1,12}[-_ ]?[0-9]{1,10}\b`)

type cue struct{ kind, value string }

// Measurement cues carry the value in base units. Other cues only need a posting key.
type recallCues map[cue]string

func recallKeys(s Side) recallCues {
	keys := recallCues{}
	add := func(kind, value string) {
		if v := canonical(value); v != "" {
			keys[cue{kind, v}] = ""
		}
	}
	for _, name := range append(slices.Clone(s.Aliases), s.Subject) {
		add("entity", name)
	}
	add("field", s.Field)
	add("scope", s.Scope)
	raw := norm.NFKC.String(s.Quote)
	for _, m := range numericUnit.FindAllStringSubmatch(raw, -1) {
		keys[cue{"unit", strings.ToLower(m[1])}] = ""
	}
	for _, m := range entityCode.FindAllString(raw, -1) {
		add("code", strings.ReplaceAll(m, "-", ""))
	}
	for _, word := range strings.Fields(canonical(s.Subject + " " + s.Field + " " + s.Condition + " " + raw)) {
		chars := []rune(word)
		if len(chars) < 2 {
			continue
		}
		if unicode.Is(unicode.Han, chars[0]) {
			for i := 0; i+2 < len(chars); i++ {
				add("fragment", string(chars[i:i+3]))
			}
		} else {
			add("fragment", word)
		}
	}
	addMeasurementCues(keys, s.Field, raw)
	return keys
}

type candidate struct {
	index, score int
	reasons      []string
}

const candidateLimit = 64

func candidatesFor(
	i int, rules []Side, cues []recallCues, buckets map[cue][]int, changed []bool, ids []string,
) ([]candidate, int) {
	hits := map[int]map[string]int{}
	for c, quantity := range cues[i] {
		list := buckets[c]
		if c.kind == "fragment" && len(list) > max(12, len(rules)/8) {
			continue
		}
		if c.kind == "measurement" && len(list) > 128 {
			continue
		}
		for _, n := range list {
			if n == i || (changed[n] && n > i) {
				continue
			}
			if c.kind == "measurement" && (rules[i].Document == rules[n].Document || quantity == cues[n][c]) {
				continue
			}
			if c.kind == "scope" && !rules[i].General && !rules[n].General {
				continue
			}
			if hits[n] == nil {
				hits[n] = map[string]int{}
			}
			hits[n][c.kind]++
		}
	}
	out := make([]candidate, 0, len(hits))
	weights := map[string]int{
		"entity": 16, "field": 12, "code": 10, "scope": 8, "measurement": 4, "unit": 3, "fragment": 1,
	}
	for n, h := range hits {
		c := candidate{index: n}
		for kind, v := range h {
			c.score += weights[kind] * min(v, 3)
			c.reasons = append(c.reasons, kind)
		}
		if c.score < 2 {
			continue
		}
		sort.Strings(c.reasons)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return ids[out[i].index] < ids[out[j].index]
	})
	return out[:min(len(out), candidateLimit)], max(0, len(out)-candidateLimit)
}
