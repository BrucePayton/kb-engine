package wiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource/connector/feishu/core"
	"github.com/Tencent/WeKnora/internal/types"
)

type m4Store struct {
	dir     string
	n, stop int
	cancel  context.CancelFunc
}

func (h *m4Store) Emit(ctx context.Context, item types.FetchedItem) error {
	if !strings.HasPrefix(item.ExternalID, "node") || !strings.Contains(string(item.Content), "Synthetic content obj"+strings.TrimPrefix(item.ExternalID, "node")) || item.Metadata["error"] != "" || item.IsDeleted {
		return fmt.Errorf("bad item: %s content=%q meta=%v", item.ExternalID, item.Content, item.Metadata)
	}
	if h.stop == h.n+1 {
		h.cancel()
		return context.Canceled
	}
	f, e := os.OpenFile(filepath.Join(h.dir, item.ExternalID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	h.n++
	_, e = f.Write(item.Content)
	return e
}
func (h *m4Store) Checkpoint(_ context.Context, c *types.SyncCursor) error {
	b, e := json.Marshal(c)
	if e != nil {
		return e
	}
	tmp := filepath.Join(h.dir, "cursor.next")
	if e = os.WriteFile(tmp, b, 0600); e != nil {
		return e
	}
	return os.Rename(tmp, filepath.Join(h.dir, "cursor.json"))
}
func TestM4LoopbackWiki640(t *testing.T) {
	base := os.Getenv("M4_FAKE_FEISHU")
	if base == "" {
		t.Skip("run scripts/m4/run.sh")
	}
	u, e := url.Parse(base)
	if e != nil || u.Hostname() != "127.0.0.1" || u.Scheme != "http" {
		t.Fatal("requires local fake")
	}
	t.Setenv("FEISHU_API_REQUESTS_PER_MINUTE", "600000")
	cfg := makeConfig(&core.Config{AppID: "m4-fixture", AppSecret: "m4-fixture-only", BaseURL: base}, []string{"space1"})
	cfg.Settings = map[string]interface{}{"parse_mode": "blocks"}
	dir := t.TempDir()
	old := core.FeishuStreamCheckpointInterval
	core.FeishuStreamCheckpointInterval = 25
	defer func() { core.FeishuStreamCheckpointInterval = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := &m4Store{dir: dir, stop: 126, cancel: cancel}
	_, err := NewConnector(core.RegionFeishu).FetchStream(ctx, cfg, nil, first)
	if !errors.Is(err, context.Canceled) || first.n != 125 {
		t.Fatalf("interruption: n=%d err=%v", first.n, err)
	}
	var saved types.SyncCursor
	raw, e := os.ReadFile(filepath.Join(dir, "cursor.json"))
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(raw, &saved); e != nil {
		t.Fatal(e)
	}
	second := &m4Store{dir: dir}
	final, e := NewConnector(core.RegionFeishu).FetchStream(context.Background(), cfg, &saved, second)
	if e != nil || final == nil || second.n != 515 {
		t.Fatalf("resume: n=%d err=%v", second.n, e)
	}
	third := &m4Store{dir: dir}
	_, e = NewConnector(core.RegionFeishu).FetchStream(context.Background(), cfg, final, third)
	if e != nil || third.n != 0 {
		t.Fatalf("unchanged: n=%d err=%v", third.n, e)
	}
	for i := 0; i < 640; i++ {
		if _, e = os.Stat(filepath.Join(dir, fmt.Sprintf("node%04d", i))); e != nil {
			t.Fatal(e)
		}
	}
	r, e := http.Get(base + "/stats")
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	var stats map[string]int
	if e = json.NewDecoder(r.Body).Decode(&stats); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 640; i += 50 {
		if stats[fmt.Sprintf("page:%d", i)] < 1 {
			t.Fatalf("missing page %d", i)
		}
	}
	t.Logf("loopback HTTP: 13 distinct pages; interrupted after %d, disk cursor resumed %d, 640 unique documents, unchanged incremental emitted %d", first.n, second.n, third.n)
}
