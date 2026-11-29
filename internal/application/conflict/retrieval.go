package conflict

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type restriction struct{ lost, kept Side }
type Restrictions map[string][]restriction

// LoadRestrictions accepts only KB IDs obtained from previously authorized source rows.
func LoadRestrictions(ctx context.Context, db *gorm.DB, ids []string) (Restrictions, error) {
	out := Restrictions{}
	if len(ids) == 0 || db == nil {
		return out, nil
	}
	var cases []Case
	err := db.WithContext(ctx).Select("kb_id,side_a,side_b,status").Where("kb_id IN ? AND status IN ?", ids, []string{"keep_a", "keep_b"}).Find(&cases).Error
	if err != nil {
		return nil, err
	}
	for _, c := range cases {
		r := restriction{c.SideB, c.SideA}
		if c.Status == "keep_b" {
			r = restriction{c.SideA, c.SideB}
		}
		out[c.KBID] = append(out[c.KBID], r)
	}
	return out, nil
}

type Reader interface {
	ConflictRestrictions(context.Context, []string) (Restrictions, error)
}

func ForReader(ctx context.Context, reader any, ids []string) (Restrictions, error) {
	if r, ok := reader.(Reader); ok {
		return r.ConflictRestrictions(ctx, ids)
	}
	return nil, nil
}

type interval struct{ start, end int }

// Locate the proven occurrence in the original source. Expanded parents can
// have different local coordinates, so only a unique quote can relocate it.
func paragraphRange(text []rune, quote string, offset int) (interval, bool) {
	q := []rune(quote)
	if len(q) == 0 {
		return interval{}, false
	}
	if offset < 0 || offset > len(text)-len(q) || string(text[offset:offset+len(q)]) != quote {
		raw := string(text)
		if strings.Count(raw, quote) != 1 {
			return interval{}, false
		}
		offset = utf8.RuneCountInString(raw[:strings.Index(raw, quote)])
	}
	end := offset + len(q)
	for offset > 0 && !(offset >= 2 && text[offset-1] == '\n' && text[offset-2] == '\n') {
		offset--
	}
	for end < len(text) {
		if end+1 < len(text) && text[end] == '\n' && text[end+1] == '\n' {
			end += 2
			break
		}
		end++
	}
	return interval{offset, end}, true
}
func omitRanges(original string, ranges []interval) string {
	if len(ranges) == 0 {
		return original
	}
	slices.SortFunc(ranges, func(a, b interval) int { return a.start - b.start })
	runes := []rune(original)
	var out strings.Builder
	cursor := 0
	for _, r := range ranges {
		if cursor < r.start {
			out.WriteString(string(runes[cursor:r.start]))
		}
		cursor = max(cursor, r.end)
	}
	out.WriteString(string(runes[cursor:]))
	return strings.TrimSpace(out.String())
}

func (p Restrictions) Chunk(c *types.Chunk) (*types.Chunk, bool) {
	if c == nil {
		return nil, false
	}
	var ranges []interval
	for _, r := range p[c.KnowledgeBaseID] {
		s := r.lost
		if c.ChunkType == types.ChunkTypeWikiPage && (c.ID == s.ID || strings.Contains(c.Content, s.Quote)) {
			return nil, true
		}
		if c.KnowledgeID != s.Document {
			continue
		}
		if s.Kind == types.ChunkTypeFAQ {
			if c.ID == s.ID {
				return nil, true
			}
			continue
		}
		switch c.ChunkType {
		case types.ChunkTypeText, types.ChunkTypeParentText:
			offset := s.Offset + s.Start - c.StartAt
			if c.ID == s.ID {
				offset = s.Start
			}
			if strings.Contains(c.Content, s.Quote) {
				span, ok := paragraphRange([]rune(c.Content), s.Quote, offset)
				if !ok {
					return nil, true
				}
				ranges = append(ranges, span)
			} else if c.ID == s.ID || (c.EndAt > c.StartAt && c.StartAt < s.Offset+s.End && s.Offset+s.Start < c.EndAt) {
				// A neighboring index chunk can contain only part of the rejected quote.
				return nil, true
			}
		default:
			return nil, true // summaries and other derivatives have no independent paragraph provenance
		}
	}
	body := omitRanges(c.Content, ranges)
	if body == c.Content {
		return c, false
	}
	if body == "" {
		return nil, true
	}
	cp := *c
	cp.Content = body
	cp.ImageInfo = ""
	cp.Metadata = nil
	cp.ContextHeader = ""
	cp.SourceContent = ""
	// Source locator quotes refer to the complete, unfiltered chunk.
	cp.SourceLocators = nil
	return &cp, true
}

func (p Restrictions) Graph(kb, doc string) bool {
	for _, r := range p[kb] {
		if r.lost.Document == doc {
			return false
		}
	}
	return true
}

func (p Restrictions) Page(page *types.WikiPage) *types.WikiPage {
	if page == nil {
		return nil
	}
	var ranges []interval
	for _, r := range p[page.KnowledgeBaseID] {
		s := r.lost
		if page.ID == s.ID && s.Kind == "wiki" {
			span, ok := paragraphRange([]rune(page.Content), s.Quote, s.Start)
			if !ok {
				return nil
			}
			ranges = append(ranges, span)
		} else if page.ID != r.kept.ID && (slices.Contains(page.ChunkRefs, s.ID) || slices.Contains(page.SourceKnowledgeIDs(), s.Document)) {
			return nil
		}
	}
	body := omitRanges(page.Content, ranges)
	if body == page.Content {
		return page
	}
	if body == "" {
		return nil
	}
	cp := *page
	cp.Content = body
	cp.Summary = ""
	return &cp
}

// EvidenceChunks applies the same restrictions when answer assembly reloads parent,
// neighbor, citation and FAQ rows after the primary search.
func EvidenceChunks(ctx context.Context, reader any, load func(context.Context, []string) ([]*types.Chunk, error), ids []string) ([]*types.Chunk, error) {
	rows, err := load(ctx, ids)
	if err != nil {
		return nil, err
	}
	kbIDs := []string{}
	for _, row := range rows {
		if row != nil && !slices.Contains(kbIDs, row.KnowledgeBaseID) {
			kbIDs = append(kbIDs, row.KnowledgeBaseID)
		}
	}
	policy, err := ForReader(ctx, reader, kbIDs)
	if err != nil {
		return nil, err
	}
	if len(policy) == 0 {
		return rows, nil
	}
	kept := make([]*types.Chunk, 0, len(rows))
	for _, row := range rows {
		if c, _ := policy.Chunk(row); c != nil {
			kept = append(kept, c)
		}
	}
	return kept, nil
}
