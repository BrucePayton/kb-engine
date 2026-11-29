package conflict

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const TaskType = "knowledge:conflict_scan"

var ErrStale = errors.New("conflict or scan version changed")

type Scope struct {
	KBID       string `gorm:"column:kb_id;primaryKey" json:"-"`
	TenantID   uint64 `json:"-"`
	Enabled    bool   `json:"enabled"`
	Generation int64  `json:"generation"`
	Scanned    int64  `json:"scanned"`
	LastRun    string `json:"-"`
	Baseline   string `json:"-"`
	Active     string `json:"active"`
}

func (Scope) TableName() string { return "conflict_scopes" }

type Scan struct {
	Diagnostics Diagnostics `gorm:"serializer:json" json:"diagnostics"`
	ID          string      `json:"id"`
	KBID        string      `gorm:"column:kb_id" json:"-"`
	Generation  int64       `json:"generation"`
	Status      string      `json:"status"`
	Processed   int         `json:"processed"`
	Total       int         `json:"total"`
	Error       string      `json:"error,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
}

func (Scan) TableName() string { return "conflict_scans" }

type Case struct {
	Topic        string      `json:"topic,omitempty"`
	SuggestionID string      `gorm:"-" json:"suggestion_id,omitempty"`
	Details      CaseDetails `gorm:"serializer:json" json:"details"`
	GroupID      string      `json:"group_id"`
	DocA         string      `json:"-"`
	DocB         string      `json:"-"`
	ID           string      `json:"id"`
	KBID         string      `gorm:"column:kb_id" json:"-"`
	KeyA         string      `json:"-"`
	KeyB         string      `json:"-"`
	SourceA      string      `json:"-"`
	SourceB      string      `json:"-"`
	SideA        Side        `gorm:"serializer:json" json:"a"`
	SideB        Side        `gorm:"serializer:json" json:"b"`
	Reason       string      `json:"reason"`
	Status       string      `json:"status"`
	Revision     int64       `json:"revision"`
	ScanID       string      `json:"scan_id"`
}

func (Case) TableName() string { return "conflict_cases" }

type Decision struct {
	SuggestionID string    `json:"suggestion_id,omitempty"`
	CaseID       string    `json:"case_id"`
	Revision     int64     `json:"revision"`
	Actor        string    `json:"actor"`
	Action       string    `json:"action"`
	CreatedAt    time.Time `json:"created_at"`
}

func (Decision) TableName() string { return "conflict_decisions" }

type Service struct {
	db     *gorm.DB
	models interfaces.ModelService
	queue  interfaces.TaskEnqueuer
}

func New(db *gorm.DB, models interfaces.ModelService, q interfaces.TaskEnqueuer) *Service {
	return &Service{db, models, q}
}

func scopeQuery(db *gorm.DB, k *types.KnowledgeBase) *gorm.DB {
	return db.Where("tenant_id = ? AND kb_id = ?", k.TenantID, k.ID)
}

// scopedRows binds tenant and KB together even for tables whose owner is inherited from their scope.
func scopedRows(db *gorm.DB, k *types.KnowledgeBase) *gorm.DB {
	return db.Where("kb_id IN (?)", scopeQuery(db.Session(&gorm.Session{NewDB: true}).Model(&Scope{}), k).Select("kb_id"))
}

func ensureScope(tx *gorm.DB, k *types.KnowledgeBase) error {
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&Scope{KBID: k.ID, TenantID: k.TenantID, Generation: 1}).Error
}

func (s *Service) Enable(ctx context.Context, k *types.KnowledgeBase, on bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureScope(tx, k); err != nil {
			return err
		}
		return scopeQuery(tx.Model(&Scope{}), k).Update("enabled", on).Error
	})
}

func (s *Service) Start(ctx context.Context, k *types.KnowledgeBase) (Scan, error) {
	var run Scan
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ensureScope(tx, k); err != nil {
			return err
		}
		var scope Scope
		if err := scopeQuery(tx.Clauses(clause.Locking{Strength: "UPDATE"}), k).First(&scope).Error; err != nil {
			return err
		}
		if scope.Active != "" {
			return tx.Where("id = ? AND kb_id = ?", scope.Active, k.ID).First(&run).Error
		}
		run = Scan{ID: uuid.NewString(), KBID: k.ID, Generation: scope.Generation, Status: "queued"}
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		res := scopeQuery(tx.Model(&Scope{}), k).Where("active = ''").Update("active", run.ID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrStale
		}
		return nil
	})
	if err == nil {
		err = s.enqueue(run.ID, k.ID, k.TenantID)
	}
	return run, err
}

type Overview struct {
	Scope Scope  `json:"scope"`
	Scans []Scan `json:"scans"`
	Cases []Case `json:"cases"`
	Total int64  `json:"total"`
}

func (s *Service) Overview(ctx context.Context, k *types.KnowledgeBase, page int) (Overview, error) {
	db := s.db.WithContext(ctx)
	var v Overview
	if err := scopeQuery(db.Select("enabled,generation,scanned,active"), k).Limit(1).Find(&v.Scope).Error; err != nil {
		return v, err
	}
	if err := scopedRows(db, k).Order("created_at DESC").Limit(10).Find(&v.Scans).Error; err != nil {
		return v, err
	}
	for i := range v.Scans {
		v.Scans[i].Diagnostics.Comparisons = nil
	}
	q := scopedRows(db.Model(&Case{}), k)
	if err := q.Count(&v.Total).Error; err != nil {
		return v, err
	}
	err := q.Order("CASE WHEN status = 'pending' THEN 0 ELSE 1 END, id").Limit(25).Offset((page - 1) * 25).Find(&v.Cases).Error
	for i := range v.Cases {
		v.Cases[i].SuggestionID = suggestionKey(v.Cases[i])
	}
	return v, err
}

func (s *Service) History(ctx context.Context, k *types.KnowledgeBase, id string) ([]Decision, error) {
	var rows []Decision
	err := scopedRows(s.db.WithContext(ctx), k).Joins("JOIN conflict_cases c ON c.id = conflict_decisions.case_id").Where("c.kb_id = ? AND c.id = ?", k.ID, id).Order("conflict_decisions.revision DESC").Find(&rows).Error
	return rows, err
}

func (s *Service) Decide(ctx context.Context, k *types.KnowledgeBase, id, actor, action string, revision int64) error {
	switch action {
	case "keep_a", "keep_b", "no_conflict", "undo":
	default:
		return errors.New("invalid conflict decision")
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return decide(tx, k, id, actor, action, revision, "") })
}

func decide(tx *gorm.DB, k *types.KnowledgeBase, id, actor, action string, revision int64, suggestion string) error {
	status := action
	if action == "undo" {
		status = "pending"
	}
	q := scopedRows(tx.Model(&Case{}), k).Where("id = ? AND kb_id = ? AND revision = ? AND status NOT IN ?", id, k.ID, revision, []string{"stale", status})
	res := q.Updates(map[string]any{"revision": revision + 1, "status": status})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		// Retried writes with the same actor, action and expected revision are idempotent.
		var n int64
		err := scopedRows(tx.Model(&Decision{}), k).Joins("JOIN conflict_cases c ON c.id=conflict_decisions.case_id AND c.revision=conflict_decisions.revision").Where("c.kb_id=? AND c.id=? AND c.revision=? AND actor=? AND action=? AND suggestion_id=?", k.ID, id, revision+1, actor, action, suggestion).Count(&n).Error
		if err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		return ErrStale
	}
	return tx.Create(&Decision{CaseID: id, Actor: actor, Action: action, Revision: revision + 1, SuggestionID: suggestion}).Error
}

type Topic struct {
	Name   string `json:"name"`
	Groups int64  `json:"groups"`
}

type GroupPage struct {
	Topics []Topic `json:"topics"`
	Groups []Group `json:"groups"`
	Total  int64   `json:"total"`
}

func (s *Service) Groups(ctx context.Context, k *types.KnowledgeBase, page int, topic string) (GroupPage, error) {
	var p GroupPage
	db := s.db.WithContext(ctx)
	group := "COALESCE(NULLIF(group_id,''),id)"
	if err := scopedRows(db.Model(&Case{}), k).Select("topic AS name, COUNT(DISTINCT " + group + ") AS groups").Where("topic<>''").Group("topic").Order("topic").Scan(&p.Topics).Error; err != nil {
		return p, err
	}
	scoped := func() *gorm.DB {
		dbq := scopedRows(db.Model(&Case{}), k)
		if topic != "" {
			dbq = dbq.Where("topic=?", topic)
		}
		return dbq
	}
	q := scoped()
	if err := q.Select("COUNT(DISTINCT " + group + ")").Scan(&p.Total).Error; err != nil {
		return p, err
	}
	var ids []string
	if err := scoped().Select(group+" AS gid").Group(group).Order("MIN(CASE WHEN status='pending' THEN 0 ELSE 1 END), gid").Limit(25).Offset((page-1)*25).Pluck(group, &ids).Error; err != nil {
		return p, err
	}
	if len(ids) == 0 {
		return p, nil
	}
	var cases []Case
	if err := scopedRows(db, k).Where(group+" IN ?", ids).Order("id").Find(&cases).Error; err != nil {
		return p, err
	}
	byID := map[string][]Case{}
	for _, c := range cases {
		gid := c.GroupID
		if gid == "" {
			gid = c.ID
		}
		c.SuggestionID = suggestionKey(c)
		byID[gid] = append(byID[gid], c)
	}
	for _, id := range ids {
		if list := byID[id]; len(list) > 0 {
			p.Groups = append(p.Groups, Group{id, groupTopic(list[0]), list})
		}
	}
	return p, nil
}
func (s *Service) Adopt(ctx context.Context, k *types.KnowledgeBase, groupID, actor string, members []Member) error {
	if len(members) == 0 || actor == "" {
		return ErrStale
	}
	sortMembers(members)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i, m := range members {
			if m.SuggestionID == "" || (i > 0 && members[i-1].CaseID == m.CaseID) {
				return ErrStale
			}
			var c Case
			res := scopedRows(tx.Clauses(clause.Locking{Strength: "UPDATE"}), k).Where("id=? AND group_id=?", m.CaseID, groupID).Limit(1).Find(&c)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 || suggestionKey(c) != m.SuggestionID || c.Details.Proof.Suggestion == nil {
				return ErrStale
			}
			if c.Revision == m.Revision && c.Status != "pending" {
				return ErrStale
			}
			if err := decide(tx, k, c.ID, actor, c.Details.Proof.Suggestion.Action, m.Revision, m.SuggestionID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) ScanReport(ctx context.Context, k *types.KnowledgeBase, id string) (Scan, error) {
	var run Scan
	err := scopedRows(s.db.WithContext(ctx), k).Where("id=?", id).First(&run).Error
	return run, err
}
