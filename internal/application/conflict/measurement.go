package conflict

import (
	"math/big"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

var measurement = regexp.MustCompile(
	`([+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+))[ \t]*` +
		`(毫米|厘米|米|分钟|小时|天|日|%|(?:mm|cm|m|min|minutes?|h|hours?|days?)\b)`,
)
var fieldWords = regexp.MustCompile(`\p{Han}+|[a-z]+`)

func measurementScale(unit string) (string, int64) {
	switch unit {
	case "毫米", "mm":
		return "length", 1
	case "厘米", "cm":
		return "length", 10
	case "米", "m":
		return "length", 1000
	case "分钟", "min", "minute", "minutes":
		return "time", 1
	case "小时", "h", "hour", "hours":
		return "time", 60
	case "天", "日", "day", "days":
		return "time", 1440
	case "%":
		return "percent", 1
	default:
		return "", 0
	}
}

func fieldLabels(text string) map[string]bool {
	labels := map[string]bool{}
	for _, word := range fieldWords.FindAllString(text, -1) {
		chars := []rune(word)
		if unicode.Is(unicode.Han, chars[0]) {
			for i := 1; i < len(chars); i++ {
				labels[string(chars[i-1:i+1])] = true
			}
		} else if len(word) >= 3 {
			labels[word] = true
		}
	}
	return labels
}

// A quantity is a recall hint only when the same clause contains a literal
// label from the extracted field. Skip multi-quantity quotes since they can
// assign different values to different fields or express a range.
func addMeasurementCues(keys recallCues, field, quote string) {
	text := strings.ReplaceAll(strings.ToLower(quote), "−", "-")
	matches := measurement.FindAllStringSubmatchIndex(text, 2)
	if len(matches) != 1 {
		return
	}
	m := matches[0]
	before, after := text[:m[0]], text[m[1]:]
	prev, _ := utf8.DecodeLastRuneInString(before)
	if strings.ContainsRune(".,+-", prev) ||
		prev <= unicode.MaxASCII && (unicode.IsLetter(prev) || unicode.IsDigit(prev)) {
		return // Part of a code, thousands-separated number or scientific notation.
	}
	if strings.HasPrefix(strings.TrimSpace(after), "/") {
		return // A rate such as metres/second is not a length.
	}
	dimension, scale := measurementScale(text[m[4]:m[5]])
	if dimension == "time" && (strings.Contains(text, "工作日") || strings.Contains(text, "工作天") ||
		strings.Contains(text, "business day") || strings.Contains(text, "working day")) {
		return
	}
	value, ok := new(big.Rat).SetString(text[m[2]:m[3]])
	if !ok || scale == 0 {
		return
	}
	quantity := value.Mul(value, big.NewRat(scale, 1)).RatString()
	if end := strings.LastIndexAny(before, ",.;!?\n，。；！？"); end >= 0 {
		_, width := utf8.DecodeRuneInString(before[end:])
		before = before[end+width:]
	}
	local := fieldLabels(before)
	for label := range fieldLabels(strings.ToLower(norm.NFKC.String(field))) {
		if local[label] {
			keys[cue{"measurement", dimension + "/" + label}] = quantity
		}
	}
}
