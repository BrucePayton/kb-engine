package conflict

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type SourcePreview struct {
	A          string `json:"a"`
	B          string `json:"b"`
	Generation int64  `json:"generation"`
}

func unavailableDocuments(db *gorm.DB, k *types.KnowledgeBase) (map[string]bool, error) {
	var ids []string
	err := db.Model(&types.Knowledge{}).Where("knowledge_base_id=? AND tenant_id=? AND enable_status='enabled' AND COALESCE(parse_status,'')<>? AND COALESCE(type,'')<>?", k.ID, k.TenantID, types.ParseStatusCompleted, types.KnowledgeTypeFAQ).Pluck("id", &ids).Error
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m, err
}

// sourceState uses only the frozen readable inputs of this generation.
func sourceState(s Side, docs snapshot, unavailable map[string]bool) string {
	if unavailable[s.Document] {
		return "unavailable"
	}
	count := 0
	var previous []rune
	prevEnd := 0
	for _, d := range docs[documentKey(s.Source)] {
		if s.Quote == "" {
			return "unavailable"
		}
		n := strings.Count(d.text, s.Quote)
		if n > 0 && s.ID == d.ID && s.Version == d.Version {
			return "current"
		}
		count += n
		// A quote can survive across the new chunk boundary without a single citable chunk.
		runes := []rune(d.text)
		if len(previous) > 0 && d.Offset <= prevEnd && d.Offset >= 0 && d.Offset+len(runes) > prevEnd {
			overlap := prevEnd - d.Offset
			if overlap <= len(previous) && string(previous[len(previous)-overlap:]) == string(runes[:overlap]) {
				joined := append(previous, runes[overlap:]...)
				if count == 0 && strings.Contains(string(joined), s.Quote) {
					return "split"
				}
				runes = joined
			}
		}
		limit := len([]rune(s.Quote))
		previous = runes[max(0, len(runes)-limit):]
		prevEnd = d.Offset + len([]rune(d.text))
	}
	switch count {
	case 0:
		return "removed"
	case 1:
		return "relocated"
	default:
		return "ambiguous"
	}
}

func (s *Service) Preview(ctx context.Context, k *types.KnowledgeBase, id string) (SourcePreview, error) {
	var preview SourcePreview
	db := s.db.WithContext(ctx)
	var scope Scope
	if err := scopeQuery(db, k).First(&scope).Error; err != nil {
		return preview, err
	}
	var c Case
	if err := scopedRows(db, k).Where("id=?", id).First(&c).Error; err != nil {
		return preview, err
	}
	unavailable, err := unavailableDocuments(db, k)
	if err != nil {
		return preview, err
	}
	sources := snapshot{}
	err = s.walkDocuments(ctx, *k, func(int64) error { return nil }, func(d document) error {
		key := documentKey(d.Source)
		if key == documentKey(c.SideA.Source) || key == documentKey(c.SideB.Source) {
			sources[key] = append(sources[key], d)
		}
		return nil
	})
	if err != nil {
		return preview, err
	}
	var end Scope
	if err := scopeQuery(db, k).First(&end).Error; err != nil {
		return preview, err
	}
	if scope.Generation != end.Generation {
		return preview, ErrStale
	}
	sources.sort()
	return SourcePreview{sourceState(c.SideA, sources, unavailable), sourceState(c.SideB, sources, unavailable), scope.Generation}, nil
}
