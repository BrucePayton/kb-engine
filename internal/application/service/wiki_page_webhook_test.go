package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	ifaces "github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type capturedWikiWebhook struct {
	Signature string
	EventHdr  string
	RawBody   []byte
	Payload   WikiWebhookPayload
}

func expectedHMACSignature(secret string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(rawBody)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newWikiWebhookTestService(t *testing.T) (context.Context, ifaces.WikiPageService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.WikiFolder{}, &types.WikiPage{}, &types.WikiPageRevision{}))
	repo := repository.NewWikiPageRepository(db)
	svc := NewWikiPageService(repo, nil, nil, nil, nil, nil)
	return context.Background(), svc, db
}

func TestWikiPageContentSHA256PopulatedAcrossOperations(t *testing.T) {
	ctx, svc, db := newWikiWebhookTestService(t)
	const kb = "kb-sha"
	seedWikiTestKnowledgeBase(t, db, kb, 7)

	created, err := svc.CreatePage(types.WithWikiEditSource(ctx, types.WikiEditSourceUser), &types.WikiPage{
		KnowledgeBaseID: kb,
		TenantID:        7,
		Slug:            "concept/digest",
		Title:           "Digest",
		PageType:        types.WikiPageTypeConcept,
		Content:         "# v1\nhello digest",
		Summary:         "v1",
	})
	require.NoError(t, err)
	require.Equal(t, types.ComputeWikiContentSHA256("# v1\nhello digest"), created.ContentSHA256)

	fetched, err := svc.GetPageBySlug(ctx, kb, "concept/digest")
	require.NoError(t, err)
	require.Equal(t, created.ContentSHA256, fetched.ContentSHA256)

	listed, err := svc.ListPages(ctx, &types.WikiPageListRequest{KnowledgeBaseID: kb, Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, listed.Pages, 1)
	require.Equal(t, created.ContentSHA256, listed.Pages[0].ContentSHA256)

	edit := *created
	edit.Content = "# v2\nupdated digest"
	updated, err := svc.UpdatePage(types.WithWikiEditSource(ctx, types.WikiEditSourceUser), &edit)
	require.NoError(t, err)
	require.Equal(t, types.ComputeWikiContentSHA256("# v2\nupdated digest"), updated.ContentSHA256)
	require.NotEqual(t, created.ContentSHA256, updated.ContentSHA256)

	reverted, err := svc.RevertPageToVersion(ctx, kb, "concept/digest", 1)
	require.NoError(t, err)
	require.Equal(t, created.ContentSHA256, reverted.ContentSHA256)
}

func TestWikiWebhookEmitsSignedEventsAndSingleFireRevert(t *testing.T) {
	const secret = "super-secret-hmac-key"
	var (
		mu       sync.Mutex
		received []capturedWikiWebhook
		eventCh  = make(chan capturedWikiWebhook, 16)
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload WikiWebhookPayload
		_ = json.Unmarshal(raw, &payload)
		item := capturedWikiWebhook{
			Signature: r.Header.Get("X-KBEngine-Signature"),
			EventHdr:  r.Header.Get("X-KBEngine-Event"),
			RawBody:   raw,
			Payload:   payload,
		}
		mu.Lock()
		received = append(received, item)
		mu.Unlock()
		eventCh <- item
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	t.Setenv(wikiWebhookURLEnv, server.URL)
	t.Setenv(wikiWebhookSecretEnv, secret)

	ctx, svc, db := newWikiWebhookTestService(t)
	const kb = "kb-webhook"
	seedWikiTestKnowledgeBase(t, db, kb, 42)

	awaitEvent := func(wantEvent string) capturedWikiWebhook {
		t.Helper()
		select {
		case item := <-eventCh:
			require.Equal(t, wantEvent, item.Payload.Event)
			require.Equal(t, wantEvent, item.EventHdr)
			require.Equal(t, expectedHMACSignature(secret, item.RawBody), item.Signature)
			require.NotEmpty(t, item.Payload.OccurredAt)
			return item
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for webhook event %q", wantEvent)
			return capturedWikiWebhook{}
		}
	}

	// 1. Create -> wiki.page.created
	created, err := svc.CreatePage(types.WithWikiEditSource(ctx, types.WikiEditSourceUser), &types.WikiPage{
		KnowledgeBaseID: kb,
		TenantID:        42,
		Slug:            "entity/acme",
		Title:           "Acme",
		PageType:        types.WikiPageTypeEntity,
		Status:          types.WikiPageStatusPublished,
		Content:         "v1 content",
		Summary:         "s1",
	})
	require.NoError(t, err)
	ev1 := awaitEvent(WikiWebhookEventCreated)
	require.Equal(t, uint64(42), ev1.Payload.TenantID)
	require.Equal(t, kb, ev1.Payload.KnowledgeBaseID)
	require.Equal(t, "entity/acme", ev1.Payload.Slug)
	require.Equal(t, created.ID, ev1.Payload.PageID)
	require.Equal(t, 1, ev1.Payload.Version)
	require.Equal(t, types.ComputeWikiContentSHA256("v1 content"), ev1.Payload.ContentSHA256)
	require.Equal(t, types.WikiPageStatusPublished, ev1.Payload.Status)

	// 2. Bookkeeping-only UpdatePage (no content change) -> must NOT emit webhook
	noop := *created
	_, err = svc.UpdatePage(types.WithWikiEditSource(ctx, types.WikiEditSourceUser), &noop)
	require.NoError(t, err)

	// 3. Real content UpdatePage -> wiki.page.updated
	edit := *created
	edit.Content = "v2 content"
	updated, err := svc.UpdatePage(types.WithWikiEditSource(ctx, types.WikiEditSourceUser), &edit)
	require.NoError(t, err)
	require.Equal(t, 2, updated.Version)
	ev2 := awaitEvent(WikiWebhookEventUpdated)
	require.Equal(t, 2, ev2.Payload.Version)
	require.Equal(t, types.ComputeWikiContentSHA256("v2 content"), ev2.Payload.ContentSHA256)

	// 4. RevertPageToVersion -> MUST emit wiki.page.reverted ONCE and NEVER wiki.page.updated
	reverted, err := svc.RevertPageToVersion(ctx, kb, "entity/acme", 1)
	require.NoError(t, err)
	require.Equal(t, 3, reverted.Version)
	ev3 := awaitEvent(WikiWebhookEventReverted)
	require.Equal(t, 3, ev3.Payload.Version)
	require.Equal(t, types.ComputeWikiContentSHA256("v1 content"), ev3.Payload.ContentSHA256)

	// 5. DeletePage -> wiki.page.deleted
	require.NoError(t, svc.DeletePage(ctx, kb, "entity/acme"))
	ev4 := awaitEvent(WikiWebhookEventDeleted)
	require.Equal(t, created.ID, ev4.Payload.PageID)
	require.Equal(t, "entity/acme", ev4.Payload.Slug)

	// Confirm no extra events arrived (e.g., no double-fire on revert or noop update).
	select {
	case extra := <-eventCh:
		t.Fatalf("unexpected extra webhook event received: %+v", extra.Payload)
	case <-time.After(150 * time.Millisecond):
	}
	mu.Lock()
	require.Len(t, received, 4)
	mu.Unlock()
}

func TestWikiWebhookNoOpWhenURLUnset(t *testing.T) {
	t.Setenv(wikiWebhookURLEnv, "")
	t.Setenv(wikiWebhookSecretEnv, "unused")

	ctx, svc, db := newWikiWebhookTestService(t)
	seedWikiTestKnowledgeBase(t, db, "kb-noop", 1)

	created, err := svc.CreatePage(ctx, &types.WikiPage{
		KnowledgeBaseID: "kb-noop",
		TenantID:        1,
		Slug:            "concept/quiet",
		Title:           "Quiet",
		PageType:        types.WikiPageTypeConcept,
		Content:         "silent",
	})
	require.NoError(t, err)
	require.Equal(t, types.ComputeWikiContentSHA256("silent"), created.ContentSHA256)
}

func TestWikiWebhookEmitsOnDurableProgressCommitUpdate(t *testing.T) {
	eventCh := make(chan WikiWebhookPayload, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload WikiWebhookPayload
		_ = json.NewDecoder(r.Body).Decode(&payload)
		eventCh <- payload
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	t.Setenv(wikiWebhookURLEnv, server.URL)
	t.Setenv(wikiWebhookSecretEnv, "progress-secret")

	repo := newPageProgressTestRepo()
	old := progressTestPage("source")
	repo.put(old)

	svc := NewWikiPageService(repo, nil, nil, nil, nil, nil)
	loaded, err := repo.GetBySlug(context.Background(), "kb-progress", "source")
	require.NoError(t, err)
	loaded.Content = "updated body under progress commit"

	updated, err := svc.UpdatePage(progressTestContext(), loaded)
	require.NoError(t, err)
	wantSHA := types.ComputeWikiContentSHA256("updated body under progress commit")
	require.Equal(t, wantSHA, updated.ContentSHA256)

	select {
	case ev := <-eventCh:
		require.Equal(t, WikiWebhookEventUpdated, ev.Event)
		require.Equal(t, "source", ev.Slug)
		require.Equal(t, wantSHA, ev.ContentSHA256)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for wiki.page.updated webhook on progress-commit path")
	}
}
