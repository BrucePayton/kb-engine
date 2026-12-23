package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractToolDataWikiPageIDs_AnyAndMapSlices(t *testing.T) {
	data := map[string]interface{}{
		"pages": []any{
			map[string]any{"wiki_page_id": "wp-1", "slug": "travel-policy"},
			map[string]any{"wiki_page_id": "wp-2", "slug": "expense-rules"},
			map[string]any{"wiki_page_id": "wp-1"},
		},
		"results": []map[string]any{
			{"wiki_page_id": "wp-2"},
			{"wiki_page_id": "wp-3"},
		},
	}

	got := extractToolDataWikiPageIDs(data)
	require.Equal(t, []string{"wp-1", "wp-2", "wp-3"}, got)
}

func TestExtractToolDataChunkIDs_SupportsAnySlices(t *testing.T) {
	data := map[string]interface{}{
		"results": []any{
			map[string]any{"chunk_id": "chk-a"},
			map[string]any{"id": "chk-b"},
			map[string]any{"chunk_id": "chk-a"},
		},
	}

	got := extractToolDataChunkIDs(data)
	require.Equal(t, []string{"chk-a", "chk-b"}, got)
}
