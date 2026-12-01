package conflict

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/models/chat"
)

type Citation struct {
	Evidence string `json:"evidence"`
	Quote    string `json:"quote"`
	SourceID string `json:"source_id,omitempty"`
	Version  string `json:"version,omitempty"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
}
type Finding struct {
	State     string     `json:"state"`
	Reason    string     `json:"reason"`
	Citations []Citation `json:"citations"`
}
type Suggestion struct {
	Action    string     `json:"action"`
	Reason    string     `json:"reason"`
	Scope     string     `json:"scope"`
	Citations []Citation `json:"citations"`
}
type ModelConfidence struct {
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}
type Proof struct {
	Gap        string             `json:"gap,omitempty"`
	Outcome    string             `json:"outcome"`
	Checks     map[string]Finding `json:"checks"`
	Reason     string             `json:"reason"`
	Query      string             `json:"query,omitempty"`
	Suggestion *Suggestion        `json:"suggestion,omitempty"`
	Confidence *ModelConfidence   `json:"confidence,omitempty"`
}

// A malformed optional score must not invalidate the model's evidence checks.
func (p *Proof) UnmarshalJSON(data []byte) error {
	type fields Proof
	var value struct {
		fields
		Confidence json.RawMessage `json:"confidence"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*p = Proof(value.fields)
	var score struct {
		Score  *float64 `json:"score"`
		Reason string   `json:"reason"`
	}
	if len(value.Confidence) > 0 && json.Unmarshal(value.Confidence, &score) == nil && score.Score != nil {
		reason := strings.TrimSpace(score.Reason)
		if *score.Score >= 0 && *score.Score <= 1 && reason != "" {
			p.Confidence = &ModelConfidence{Score: *score.Score, Reason: reason}
		}
	}
	return nil
}

type verdict struct {
	Confirmed  bool
	Reason     string
	Proof      Proof
	Expansions int
}

var obligations = []string{"identity", "field_dependency", "condition_overlap", "incompatible_outcomes", "context_complete"}

type evidenceBlock struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Version string `json:"version"`
	Start   int    `json:"start"`
	Text    string `json:"text"`
}
type snapshot map[string][]document

func documentKey(s Source) string {
	if s.Kind == "faq" {
		return digest(s.Kind, s.Document, s.ID)
	}
	return digest(s.Kind, s.Document)
}
func (docs snapshot) sort() {
	for _, parts := range docs {
		sort.Slice(parts, func(i, j int) bool {
			if parts[i].Offset != parts[j].Offset {
				return parts[i].Offset < parts[j].Offset
			}
			return parts[i].ID < parts[j].ID
		})
	}
}
func appendBlock(blocks []evidenceBlock, label string, d document, start, end int) []evidenceBlock {
	runes := []rune(d.text)
	if start < 0 || end > len(runes) || start >= end {
		return blocks
	}
	for _, b := range blocks {
		if strings.HasPrefix(b.ID, label+"/") && b.Source == d.ID && b.Start <= start && b.Start+utf8.RuneCountInString(b.Text) >= end {
			return blocks
		}
	}
	return append(blocks, evidenceBlock{fmt.Sprintf("%s/%d", label, len(blocks)), d.ID, d.Version, start, string(runes[start:end])})
}
func expand(blocks []evidenceBlock, label string, s Side, parts []document, round int, query string) []evidenceBlock {
	n := slices.IndexFunc(parts, func(d document) bool { return d.ID == s.ID })
	if n < 0 {
		return blocks
	}
	if round == 1 {
		d := parts[n]
		end := s.PassageStart + utf8.RuneCountInString(s.Passage)
		blocks = appendBlock(blocks, label, d, max(0, s.PassageStart-1200), s.PassageStart)
		blocks = appendBlock(blocks, label, d, end, min(utf8.RuneCountInString(d.text), end+1200))
		if n > 0 {
			p := parts[n-1]
			l := utf8.RuneCountInString(p.text)
			blocks = appendBlock(blocks, label, p, max(0, l-1200), l)
		}
		if n+1 < len(parts) {
			p := parts[n+1]
			blocks = appendBlock(blocks, label, p, 0, min(1200, utf8.RuneCountInString(p.text)))
		}
		return blocks
	}
	terms := strings.Fields(query)
	terms = append(terms, s.Field, s.Subject)
	for _, term := range terms {
		if utf8.RuneCountInString(term) < 2 {
			continue
		}
		for _, d := range parts {
			for offset := 0; offset < len(d.text); {
				i := strings.Index(d.text[offset:], term)
				if i < 0 {
					break
				}
				i += offset
				offset = i + len(term)
				pos := utf8.RuneCountInString(d.text[:i])
				next := appendBlock(blocks, label, d, max(0, pos-500), min(utf8.RuneCountInString(d.text), pos+700))
				if len(next) > len(blocks) {
					return next
				}
			}
		}
	}
	return blocks
}

// Make every catalog entry an exact source span. Models select server IDs, and
// the server supplies the original quotation, its version and rune offsets.
func catalog(blocks []evidenceBlock) []evidenceBlock {
	var out []evidenceBlock
	for _, block := range blocks {
		chars := []rune(block.Text)
		n := 0
		for start := 0; start < len(chars); {
			end := start + 1
			for end < len(chars) && end-start < 500 && chars[end-1] != '。' && chars[end-1] != '\n' {
				end++
			}
			piece := string(chars[start:end])
			if strings.TrimSpace(piece) != "" {
				item := block
				if n > 0 {
					item.ID = fmt.Sprintf("%s.%d", block.ID, n)
				}
				item.Start += start
				item.Text = piece
				out = append(out, item)
				n++
			}
			start = end
		}
	}
	return out
}

const proofPrompt = `Judge only the specific rule_a and rule_b. Use the supplied original-source blocks. Check identity (same governed entity), field_dependency (same decision field or a proven dependency), condition_overlap, incompatible_outcomes (after accounting for priority and exceptions), and context_complete (definitions, scope, dates and exceptions sufficient for the comparison). Each check must state "yes", "no" or "unknown". For each decisive check cite original block IDs on BOTH sides. Choose one or more actual IDs per side. Cite the condition and outcome clauses themselves, with their definitions and headers when needed. The server resolves IDs to exact quotations. A single disproven substantive check suffices for exclusion. Confirmation requires all five supported. Never infer an exception solely from the two documents disagreeing. If evidence is incomplete supply brief literal search terms in query. Use this JSON form: {"checks":{"identity":{"state":"yes","reason":"...","citations":[{"evidence":"a/0"},{"evidence":"b/1"}]}},"reason":"...","query":"","suggestion":null}. Supply each applicable named check using this same structure and the actual IDs in the input. An optional suggestion {"action":"keep_a" or "keep_b","reason":"...","scope":"...","citations":[...]} requires an explicit source-grounded basis for preferring a side. Use the evidence language for explanations.`

const confidencePrompt = `
After completing the evidence checks, optionally include
"confidence":{"score":<number from 0 to 1>,"reason":"<brief evidence-based rationale>"}.
Score your confidence that the two rules cannot both be followed in the same situation. Omit it when unavailable.`

func verifyCitations(refs []Citation, blocks []evidenceBlock) bool {
	var a, b bool
	for i, r := range refs {
		n := slices.IndexFunc(blocks, func(block evidenceBlock) bool { return block.ID == r.Evidence })
		if n < 0 {
			return false
		}
		block := blocks[n]
		if r.Quote == "" {
			r.Quote = block.Text
		}
		if strings.Count(block.Text, r.Quote) != 1 {
			return false
		}
		r.SourceID = block.Source
		r.Version = block.Version
		r.Start = block.Start + utf8.RuneCountInString(block.Text[:strings.Index(block.Text, r.Quote)])
		r.End = r.Start + utf8.RuneCountInString(r.Quote)
		refs[i] = r
		a = a || strings.HasPrefix(block.ID, "a/")
		b = b || strings.HasPrefix(block.ID, "b/")
	}
	return a && b
}
func validateProof(p *Proof, blocks []evidenceBlock) {
	for name := range p.Checks {
		if !slices.Contains(obligations, name) {
			delete(p.Checks, name)
		}
	}
	p.Outcome = "confirmed"
	for _, name := range obligations {
		f := p.Checks[name]
		valid := verifyCitations(f.Citations, blocks)
		if !valid || strings.TrimSpace(f.Reason) == "" || (f.State != "yes" && f.State != "no") {
			f.State = "unknown"
			if !valid {
				f.Citations = nil
			}
		}
		p.Checks[name] = f
		if f.State == "no" && name != "context_complete" {
			p.Outcome = "excluded"
		} else if f.State != "yes" && p.Outcome != "excluded" {
			p.Outcome = "insufficient"
		}
	}
	s := p.Suggestion
	if s != nil && (p.Outcome != "confirmed" || (s.Action != "keep_a" && s.Action != "keep_b") || strings.TrimSpace(s.Scope) == "" || strings.TrimSpace(s.Reason) == "" || !verifyCitations(s.Citations, blocks)) {
		p.Suggestion = nil
	}
}
func judge(ctx context.Context, m chat.Chat, a, b Side, docs snapshot) (verdict, error) {
	blocks := []evidenceBlock{{"a/0", a.ID, a.Version, a.PassageStart, a.Passage}, {"b/1", b.ID, b.Version, b.PassageStart, b.Passage}}
	round := 0
	var assessment *ModelConfidence
	for _, stage := range []string{"assess", "review"} {
		for {
			var p Proof
			spans := catalog(blocks)
			input := map[string]any{"rule_a": a.Rule, "rule_b": b.Rule, "blocks": spans}
			err := ask(ctx, m, stage, "Independently examine the evidence. "+proofPrompt+confidencePrompt, input, &p)
			if err != nil {
				return verdict{}, err
			}
			if p.Checks == nil || strings.TrimSpace(p.Reason) == "" {
				return verdict{}, fmt.Errorf("incomplete %s proof", stage)
			}
			validateProof(&p, spans)
			if p.Outcome == "insufficient" && round < 2 {
				prior := len(blocks)
				for round < 2 && len(blocks) == prior {
					round++
					blocks = expand(blocks, "a", a, docs[documentKey(a.Source)], round, p.Query)
					blocks = expand(blocks, "b", b, docs[documentKey(b.Source)], round, p.Query)
				}
				if len(blocks) > prior {
					continue
				}
			}
			if p.Outcome != "confirmed" {
				p.Confidence = nil
				return verdict{false, p.Reason, p, round}, nil
			}
			if stage == "review" {
				if assessment == nil || p.Confidence == nil {
					p.Confidence = nil
				} else if assessment.Score <= p.Confidence.Score {
					p.Confidence = assessment
				}
				return verdict{true, p.Reason, p, round}, nil
			}
			assessment = p.Confidence
			break
		}
	}
	return verdict{}, fmt.Errorf("missing independent review")
}
