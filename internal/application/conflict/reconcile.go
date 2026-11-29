package conflict

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type CaseDetails struct {
	Proof          Proof    `json:"proof"`
	Recall         []string `json:"recall,omitempty"`
	Aliases        []string `json:"aliases,omitempty"`
	Reconciliation string   `json:"reconciliation,omitempty"`
}
type Comparison struct {
	Quotes    []string `json:"quotes"`
	Pair      string   `json:"pair"`
	Sources   []string `json:"sources"`
	Recall    []string `json:"recall"`
	Outcome   string   `json:"outcome"`
	Reason    string   `json:"reason"`
	Disproven []string `json:"disproven,omitempty"`
}
type Diagnostics struct {
	Planned          int          `json:"planned"`
	InterruptedStage string       `json:"interrupted_stage,omitempty"`
	InvalidOutputs   int          `json:"invalid_outputs"`
	Rules            int          `json:"rules"`
	Supplements      int          `json:"supplements"`
	Uncovered        int          `json:"uncovered"`
	Candidates       int          `json:"candidates"`
	Truncated        int          `json:"truncated"`
	Confirmed        int          `json:"confirmed"`
	Excluded         int          `json:"excluded"`
	Insufficient     int          `json:"insufficient"`
	Expansions       int          `json:"expansions"`
	Rebound          int          `json:"rebound"`
	Removed          int          `json:"removed"`
	Retained         int          `json:"retained"`
	Comparisons      []Comparison `json:"comparisons,omitempty"`
}

func (d *Diagnostics) record(id string, a, b Side, reasons []string, v verdict) {
	d.Candidates++
	if v.Proof.Gap != "" {
		d.InvalidOutputs++
	}
	d.Expansions += v.Expansions
	switch v.Proof.Outcome {
	case "confirmed":
		d.Confirmed++
	case "excluded":
		d.Excluded++
	case "insufficient":
		d.Insufficient++
	}
	var disproven []string
	for _, name := range obligations {
		if f := v.Proof.Checks[name]; f.State == "no" {
			disproven = append(disproven, name)
		}
	}
	d.Comparisons = append(d.Comparisons, Comparison{Quotes: []string{a.Quote, b.Quote}, Pair: id, Sources: []string{a.ID, b.ID}, Recall: reasons, Outcome: v.Proof.Outcome, Reason: v.Reason, Disproven: disproven})
}

func ordered(a, b string) []string {
	if a > b {
		return []string{b, a}
	}
	return []string{a, b}
}

// Preserve operators, units and negation when matching semantics across runs.
func semanticText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFKC.String(s)), " "))
}
func sideMeaning(s Side) string {
	return digest(semanticText(s.Subject), semanticText(s.Field), semanticText(s.Condition), semanticText(s.Conclusion))
}
func location(c Case) string { return digest(ordered(c.KeyA, c.KeyB)...) }
func related(a, b Side) bool {
	if documentKey(a.Source) != documentKey(b.Source) || sideMeaning(a) != sideMeaning(b) {
		return false
	}
	if a.Quote == b.Quote {
		return true
	}
	short, long := a.Quote, b.Quote
	if utf8.RuneCountInString(short) > utf8.RuneCountInString(long) {
		short, long = long, short
	}
	return utf8.RuneCountInString(short)*5 >= utf8.RuneCountInString(long)*4 && strings.Contains(long, short)
}
func orientation(c, old Case) (bool, bool) {
	direct := related(c.SideA, old.SideA) && related(c.SideB, old.SideB)
	swap := related(c.SideA, old.SideB) && related(c.SideB, old.SideA)
	return swap, direct != swap
}
func swapSides(c *Case) {
	c.SideA, c.SideB = c.SideB, c.SideA
	c.KeyA, c.KeyB = c.KeyB, c.KeyA
	c.SourceA, c.SourceB = c.SourceB, c.SourceA
	flip := func(refs []Citation) {
		for i, r := range refs {
			if strings.HasPrefix(r.Evidence, "a/") {
				refs[i].Evidence = "b/" + r.Evidence[2:]
			} else if strings.HasPrefix(r.Evidence, "b/") {
				refs[i].Evidence = "a/" + r.Evidence[2:]
			}
		}
	}
	for _, f := range c.Details.Proof.Checks {
		flip(f.Citations)
	}
	if s := c.Details.Proof.Suggestion; s != nil {
		flip(s.Citations)
		if s.Action == "keep_a" {
			s.Action = "keep_b"
		} else {
			s.Action = "keep_a"
		}
	}
}
func reconcile(tx *gorm.DB, run Scan, r *scanResult) error {
	var old []Case
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("kb_id=?", run.KBID).Order("id").Find(&old).Error; err != nil {
		return err
	}
	byDocs := map[string][]int{}
	docPair := func(c Case) string {
		return digest(ordered(documentKey(c.SideA.Source), documentKey(c.SideB.Source))...)
	}
	for i, c := range old {
		k := docPair(c)
		byDocs[k] = append(byDocs[k], i)
	}
	type match struct {
		i    int
		swap bool
	}
	matches := make([][]match, len(r.cases))
	uses := map[int]int{}
	exact := map[string]int{}
	for i, c := range old {
		exact[c.ID] = i
	}
	for i, c := range r.cases {
		if n, ok := exact[c.ID]; ok {
			matches[i] = []match{{n, false}}
			uses[n]++
			continue
		}
		for _, n := range byDocs[docPair(c)] {
			if swap, ok := orientation(c, old[n]); ok {
				matches[i] = append(matches[i], match{n, swap})
				uses[n]++
			}
		}
	}
	kept := map[string]bool{}
	for i, c := range r.cases {
		if len(matches[i]) == 1 && uses[matches[i][0].i] == 1 {
			m := matches[i][0]
			o := old[m.i]
			if m.swap {
				swapSides(&c)
			}
			c.ID = o.ID
			c.Status = o.Status
			c.Revision = o.Revision
			c.Details.Aliases = slices.Clone(o.Details.Aliases)
			if location(c) != location(o) {
				last := location(o)
				if !slices.Contains(c.Details.Aliases, last) {
					c.Details.Aliases = append(c.Details.Aliases, last)
				}
				c.Details.Reconciliation = "rebound"
				r.diagnostics.Rebound++
			}
			if o.Status == "stale" {
				c.Status = "pending"
				var last Decision
				if err := tx.Where("case_id=?", o.ID).Order("revision DESC").Limit(1).Find(&last).Error; err != nil {
					return err
				}
				if last.Action != "" && last.Action != "undo" {
					c.Status = last.Action
				}
			}
			if o.Status == "stale" || location(c) != location(o) || o.SourceA != c.SourceA || o.SourceB != c.SourceB || o.SideA.Version != c.SideA.Version || o.SideB.Version != c.SideB.Version || suggestionKey(o) != suggestionKey(c) {
				c.Revision++
			}
		} else if _, exists := exact[c.ID]; exists {
			// Preserve the original audit chain when several new rules could claim it.
			c.ID = digest(c.ID, run.ID, fmt.Sprint(i))
		}
		c.Topic = groupTopic(c)
		c.GroupID = digest(ordered(sideMeaning(c.SideA), sideMeaning(c.SideB))...)
		if c.SideA.Kind == "text" {
			c.DocA = c.SideA.Document
		}
		if c.SideB.Kind == "text" {
			c.DocB = c.SideB.Document
		}
		if err := tx.Save(&c).Error; err != nil {
			return err
		}
		kept[c.ID] = true
	}
	for i, c := range old {
		if kept[c.ID] {
			continue
		}
		status := c.Status
		previousState := c.Details.Reconciliation
		a := sourceState(c.SideA, r.docs, r.unavailable)
		b := sourceState(c.SideB, r.docs, r.unavailable)
		switch {
		case uses[i] > 0:
			c.Details.Reconciliation = "ambiguous"
			status = "stale"
		case a == "unavailable" || b == "unavailable":
			c.Details.Reconciliation = "unavailable"
			status = "stale"
		case a == "removed" || b == "removed":
			c.Details.Reconciliation = "source_removed"
			status = "stale"
			r.diagnostics.Removed++
		case r.outcomes[digest(append([]string{run.KBID}, ordered(c.KeyA, c.KeyB)...)...)] == "excluded":
			c.Details.Reconciliation = "excluded"
			status = "stale"
		default:
			c.Details.Reconciliation = "source_present"
			if a != "current" || b != "current" {
				status = "stale"
			}
			r.diagnostics.Retained++
		}
		if status == c.Status && previousState == c.Details.Reconciliation {
			continue
		}
		if status != c.Status {
			c.Revision++
			c.Status = status
		}
		if err := tx.Save(&c).Error; err != nil {
			return err
		}
	}
	return nil
}

func suggestionKey(c Case) string {
	s := c.Details.Proof.Suggestion
	if s == nil {
		return ""
	}
	inputs := []string{c.ID, c.KeyA, c.KeyB, s.Action, s.Scope, s.Reason}
	for _, r := range s.Citations {
		inputs = append(inputs, r.SourceID, r.Version, r.Quote, fmt.Sprint(r.Start))
	}
	return digest(inputs...)
}

type Member struct {
	CaseID       string `json:"case_id" binding:"required"`
	Revision     int64  `json:"revision" binding:"min=1"`
	SuggestionID string `json:"suggestion_id" binding:"required"`
}
type Group struct {
	ID    string `json:"id"`
	Topic string `json:"topic"`
	Cases []Case `json:"cases"`
}

func groupTopic(c Case) string {
	fields := ordered(c.SideA.Field, c.SideB.Field)
	return strings.Join(slices.Compact(fields), " / ")
}
func sortMembers(m []Member) { sort.Slice(m, func(i, j int) bool { return m[i].CaseID < m[j].CaseID }) }
