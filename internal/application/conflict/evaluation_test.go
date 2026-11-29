package conflict

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type countedChat struct {
	unusedChatMethods
	calls int
}

func (m *countedChat) Chat(ctx context.Context, in []chat.Message, opt *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	return m.unusedChatMethods.Chat(ctx, in, opt)
}

// TestConflictGold runs the original six synthetic two-document cases against the real
// scan path on an explicitly configured endpoint. Labels never enter the model input.
func TestConflictGold(t *testing.T) {
	modelName := os.Getenv("CONFLICT_EVAL_MODEL")
	if modelName == "" {
		t.Skip("set CONFLICT_EVAL_MODEL and CONFLICT_EVAL_BASE_URL for live model evaluation")
	}
	base := os.Getenv("CONFLICT_EVAL_BASE_URL")
	require.NotEmpty(t, base)
	m, err := chat.NewRemoteChat(&chat.ChatConfig{Source: types.ModelSourceRemote, Provider: os.Getenv("CONFLICT_EVAL_PROVIDER"), BaseURL: base, ModelName: modelName, APIKey: os.Getenv("CONFLICT_EVAL_API_KEY")})
	require.NoError(t, err)
	var fixtures struct {
		Cases []struct {
			ID, Expected string
			A, B         struct{ Title, Body string }
		}
	}
	raw, err := os.ReadFile("testdata/cross_document_gold.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &fixtures))
	require.Len(t, fixtures.Cases, 6)
	for _, sample := range fixtures.Cases {
		t.Run(sample.ID, func(t *testing.T) {
			db, k := fixtureDatabase(t)
			for i, src := range []struct{ Title, Body string }{sample.A, sample.B} {
				id := []string{"a", "b"}[i]
				require.NoError(t, db.Create(&types.Knowledge{ID: id, KnowledgeBaseID: k.ID, TenantID: k.TenantID, Title: src.Title, ParseStatus: "completed", EnableStatus: "enabled"}).Error)
				require.NoError(t, db.Create(&types.Chunk{ID: id, SeqID: int64(i + 1), KnowledgeID: id, KnowledgeBaseID: k.ID, TenantID: k.TenantID, ChunkType: "text", Content: src.Body, IsEnabled: true}).Error)
			}
			counter := &countedChat{unusedChatMethods: m}
			q := &recordedQueue{}
			svc := New(db, modelService{model: counter}, q)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, err := svc.Start(ctx, k)
			require.NoError(t, err)
			require.NoError(t, svc.Handle(ctx, q.task))
			v, err := svc.Overview(ctx, k, 1)
			require.NoError(t, err)
			require.Equal(t, "completed", v.Scans[0].Status)
			matches := 0
			for _, c := range v.Cases {
				if c.SourceA != c.SourceB {
					matches++
				}
			}
			var candidates int64
			require.NoError(t, db.Model(&cacheRow{}).Where("payload LIKE ?", "{\"Confirmed\":%").Count(&candidates).Error)
			t.Logf("candidate pairs=%d confirmed cross-document pairs=%d model calls=%d", candidates, matches, counter.calls)
			require.Equal(t, sample.Expected == "confirmed", matches > 0)
		})
	}
}
