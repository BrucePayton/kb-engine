package docparser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDSCEngineRegistryAndDefaultRouting(t *testing.T) {
	t.Cleanup(ResetDSCConfig)

	// Without DSC configured, existing default routing stays untouched.
	ResetDSCConfig()
	t.Setenv("DSC_DOCUMENT_PROCESSING_URL", "")
	t.Setenv("DSC_DOCUMENT_PROCESSING_ENABLED", "")

	avail, _ := (&dscEngine{}).CheckAvailable(true, nil)
	assert.False(t, avail)
	assert.NotEqual(t, DSCEngineName, types.DefaultParserEngine("pdf"))
	assert.NotEqual(t, DSCEngineName, types.DefaultParserEngine("csv"))

	// When DSC is configured, supported formats route to "dsc" unless overridden.
	ConfigureDSC(DSCConfig{
		Enabled: true,
		URL:     "http://127.0.0.1:5630",
		APIKey:  "secret-key",
	})
	avail, _ = (&dscEngine{}).CheckAvailable(true, nil)
	assert.True(t, avail)

	for _, ft := range []string{"pdf", "docx", "doc", "csv", "xlsx", "xls", "pptx", "ppt", "html", "htm", "txt", "md", "markdown", "png", "jpg", "jpeg", "webp"} {
		assert.Equal(t, DSCEngineName, types.DefaultParserEngine(ft), "format=%s", ft)
	}
	assert.Equal(t, "", types.DefaultParserEngine("url"))
	assert.Equal(t, "", types.DefaultParserEngine("json"))

	// Explicit parser_engine_rules must still override DefaultParserEngine.
	cfg := types.ChunkingConfig{
		ParserEngineRules: []types.ParserEngineRule{
			{FileTypes: []string{"pdf"}, Engine: MinerUEngineName},
		},
	}
	assert.Equal(t, MinerUEngineName, cfg.ResolveParserEngine("pdf"))
	assert.Equal(t, DSCEngineName, cfg.ResolveParserEngine("docx"))

	// Never read DSC URL from tenant overrides.
	ResetDSCConfig()
	_, err := NewReader(context.Background(), DSCEngineName, "pdf", false, ReaderDeps{
		Overrides: map[string]string{
			"dsc_url": "http://evil.internal:9999",
		},
	})
	require.Error(t, err)
}

func TestDSCReader_InlineExtractionUUIDv5HeadersAndBlocks(t *testing.T) {
	var capturedHeaders http.Header
	var capturedBody dscExtractionJSONRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, dscExtractionsPath, r.URL.Path)
		capturedHeaders = r.Header.Clone()
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &capturedBody))

		w.Header().Set("X-DSC-Pool", "fast")
		w.Header().Set("X-DSC-Cache", "HIT")
		w.Header().Set("X-DSC-Parser-Version", "2.1.0")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dscExtractionResponse{
			SchemaVersion: "2.0",
			RequestID:     capturedBody.RequestID,
			Processor:     "dsc",
			ExtractionID:  "dscx_1234",
			Title:         "应急预案",
			ContentSHA256: capturedBody.ContentSHA256,
			Blocks: []dscBlock{
				{
					BlockID:  "b1",
					Kind:     "heading",
					Text:     "第一章 应急响应",
					Metadata: map[string]any{"heading_level": float64(2)},
				},
				{
					BlockID: "b2",
					Kind:    "table",
					Text:    "| 列1 | 列2 |\n| --- | --- |\n| A | B |",
				},
				{
					BlockID: "b3",
					Kind:    "paragraph",
					Text:    "正文段落",
				},
				{
					BlockID: "b4",
					Kind:    "image",
					Text:    "![图1](img_1.png)",
					Metadata: map[string]any{
						"original_ref": "img_1.png",
						"filename":     "img_1.png",
						"mime_type":    "image/png",
						"content_b64":  base64.StdEncoding.EncodeToString([]byte("png-bytes")),
					},
				},
			},
		})
	}))
	defer srv.Close()

	reader, err := NewDSCReader(DSCConfig{
		Enabled:        true,
		URL:            srv.URL,
		APIKey:         "test-api-key",
		InlineMaxBytes: 4 * 1024 * 1024,
		StreamMaxBytes: 50 * 1024 * 1024,
	})
	require.NoError(t, err)

	content := []byte("hello world docx bytes")
	sum := sha256.Sum256(content)
	wantSHA := hex.EncodeToString(sum[:])

	res, err := reader.Read(context.Background(), &types.ReadRequest{
		FileContent:     content,
		FileName:        "应急预案.docx",
		FileType:        "docx",
		RequestID:       "req-42",
		TenantID:        17,
		KnowledgeBaseID: "kb-abc",
		KnowledgeID:     "k-xyz",
		SyncLogID:       "sync-999",
		DataSourceID:    "ds-1",
	})
	require.NoError(t, err)

	// Verify headers
	assert.Equal(t, "test-api-key", capturedHeaders.Get("X-API-Key"))
	assert.Equal(t, "req-42", capturedHeaders.Get("X-Request-ID"))
	assert.Equal(t, "batch", capturedHeaders.Get("X-Priority"))
	assert.Equal(t, "kb-engine", capturedHeaders.Get("X-Caller-Service"))
	assert.Equal(t, "auto", capturedHeaders.Get("X-Processing-Pool"))
	assert.Equal(t, "docx", capturedHeaders.Get("X-File-Ext"))
	assert.Equal(t, "22", capturedHeaders.Get("X-File-Size-Bytes"))
	assert.NotEmpty(t, capturedHeaders.Get("Idempotency-Key"))

	// Verify deterministic UUIDv5 matching Python uuid.uuid5(NAMESPACE_URL, ...)
	assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("kbengine:tenant:17")).String(), capturedBody.TenantID)
	assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("kbengine:kb:kb-abc")).String(), capturedBody.WorkspaceID)
	assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("kbengine:knowledge:k-xyz")).String(), capturedBody.KnowledgeItemID)
	assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("kbengine:job:sync-999")).String(), capturedBody.IngestionJobID)
	assert.Equal(t, wantSHA, capturedBody.ContentSHA256)
	require.NotNil(t, capturedBody.ContentB64)
	assert.Equal(t, base64.StdEncoding.EncodeToString(content), *capturedBody.ContentB64)

	// Verify assembled markdown, ImageRefs, and Metadata
	assert.Contains(t, res.MarkdownContent, "## 第一章 应急响应")
	assert.Contains(t, res.MarkdownContent, "| 列1 | 列2 |")
	assert.Contains(t, res.MarkdownContent, "正文段落")
	assert.Contains(t, res.MarkdownContent, "![图1](img_1.png)")
	require.Len(t, res.ImageRefs, 1)
	assert.Equal(t, "img_1.png", res.ImageRefs[0].OriginalRef)
	assert.Equal(t, []byte("png-bytes"), res.ImageRefs[0].ImageData)
	assert.Equal(t, "fast", res.Metadata["pool_used"])
	assert.Equal(t, "dscx_1234", res.Metadata["extraction_id"])
	assert.Equal(t, "true", res.Metadata["cache_hit"])
}

func TestDSCReader_StreamAndSourceRefRouting(t *testing.T) {
	var streamCalled atomic.Bool
	var sourceRefCalled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case dscExtractionsStreamPath:
			streamCalled.Store(true)
			assert.Equal(t, "interactive", r.Header.Get("X-Priority"))
			assert.Equal(t, "pdf", r.Header.Get("X-File-Ext"))
			assert.Equal(t, "21", r.Header.Get("X-File-Size-Bytes"))
			mr, err := r.MultipartReader()
			require.NoError(t, err)
			var gotMeta dscExtractionMetadata
			var gotFile []byte
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				require.NoError(t, err)
				data, err := io.ReadAll(part)
				require.NoError(t, err)
				if part.FormName() == "metadata" {
					require.NoError(t, json.Unmarshal(data, &gotMeta))
				} else if part.FormName() == "file" {
					gotFile = data
				}
			}
			assert.Equal(t, "stream.pdf", gotMeta.FileName)
			assert.Equal(t, "streamed-pdf-payload", string(gotFile))
			w.Header().Set("X-DSC-Pool", "slow")
			w.Header().Set("X-DSC-Cache", "MISS")
			_ = json.NewEncoder(w).Encode(dscExtractionResponse{
				ExtractionID: "dscx_stream",
				Blocks:       []dscBlock{{Kind: "paragraph", Text: "streamed ok"}},
			})
		case dscExtractionsPath:
			sourceRefCalled.Store(true)
			assert.Equal(t, "pdf", r.Header.Get("X-File-Ext"))
			assert.Equal(t, "62914560", r.Header.Get("X-File-Size-Bytes"))
			var reqBody dscExtractionJSONRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&reqBody))
			require.Nil(t, reqBody.ContentB64)
			require.NotNil(t, reqBody.SourceRef)
			assert.Equal(t, strings.Repeat("ab", 32), reqBody.ContentSHA256)
			assert.Equal(t, "s3", reqBody.SourceRef.Scheme)
			assert.Equal(t, "kb-bucket", reqBody.SourceRef.Bucket)
			assert.Equal(t, "tenants/1/big.pdf", reqBody.SourceRef.ObjectKey)
			assert.Equal(t, int64(60*1024*1024), reqBody.SourceRef.ExpectedSizeBytes)
			w.Header().Set("X-DSC-Pool", "slow")
			w.Header().Set("X-DSC-Cache", "BYPASS")
			_ = json.NewEncoder(w).Encode(dscExtractionResponse{
				ExtractionID: "dscx_ref",
				Blocks:       []dscBlock{{Kind: "paragraph", Text: "source ref ok"}},
			})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	reader, err := NewDSCReader(DSCConfig{
		Enabled:        true,
		URL:            srv.URL,
		InlineMaxBytes: 10,
		StreamMaxBytes: 1024,
	})
	require.NoError(t, err)

	// Tier 2: OpenStream -> /extractions/stream
	resStream, err := reader.Read(context.Background(), &types.ReadRequest{
		FileName:        "stream.pdf",
		FileType:        "pdf",
		TenantID:        1,
		KnowledgeBaseID: "kb1",
		KnowledgeID:     "k1",
		FileSize:        21,
		OpenStream: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("streamed-pdf-payload"))), nil
		},
	})
	require.NoError(t, err)
	assert.True(t, streamCalled.Load())
	assert.Equal(t, "streamed ok", resStream.MarkdownContent)
	assert.Equal(t, "false", resStream.Metadata["cache_hit"])

	// Tier 3: > StreamMaxBytes with StorageKey -> source_ref on /extractions
	resRef, err := reader.Read(context.Background(), &types.ReadRequest{
		FileName:        "big.pdf",
		FileType:        "pdf",
		TenantID:        1,
		KnowledgeBaseID: "kb1",
		KnowledgeID:     "k2",
		FileSize:        60 * 1024 * 1024,
		StorageKey:      "s3://kb-bucket/tenants/1/big.pdf", ContentSHA256: strings.Repeat("ab", 32),
	})
	require.NoError(t, err)
	assert.True(t, sourceRefCalled.Load())
	assert.Equal(t, "source ref ok", resRef.MarkdownContent)
}

func TestDSCReader_RateLimitedRetryAndTypedError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error_code":"POOL_QUEUE_FULL","message":"busy"}`))
			return
		}
		if n == 2 {
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error_code":"MEMORY_PRESSURE","message":"overloaded"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(dscExtractionResponse{
			ExtractionID: "dscx_ok",
			Blocks:       []dscBlock{{Kind: "paragraph", Text: "ok"}},
		})
	}))
	defer srv.Close()

	reader, err := NewDSCReader(DSCConfig{
		Enabled: true,
		URL:     srv.URL,
	})
	require.NoError(t, err)
	// Keep test fast: shortBurstMaxWait = 2s, retry-after=1s retries in-process; retry-after=12s returns ErrDocParserRateLimited.
	reader.shortBurstMaxWait = 2 * time.Second
	reader.shortBurstRetries = 2

	_, err = reader.Read(context.Background(), &types.ReadRequest{
		FileContent:     []byte("abc"),
		FileName:        "a.txt",
		FileType:        "txt",
		TenantID:        1,
		KnowledgeBaseID: "kb",
		KnowledgeID:     "k",
	})
	require.Error(t, err)
	var rateErr *ErrDocParserRateLimited
	require.True(t, errors.As(err, &rateErr))
	assert.Equal(t, http.StatusServiceUnavailable, rateErr.StatusCode)
	assert.Equal(t, 12*time.Second, rateErr.RetryAfter)
	assert.Equal(t, "MEMORY_PRESSURE", rateErr.ErrorCode)
	assert.Equal(t, int32(2), calls.Load(), "1s burst retried once; 12s returned immediately for Asynq RetryDelayFunc")
	assert.True(t, strings.Contains(err.Error(), "12s"))
}

// Opt-in real HTTP smoke test against DSC's actual document-processing API.
func TestDSCLiveTextTransports(t *testing.T) {
	url := os.Getenv("KBE_TEST_DSC_URL")
	if url == "" {
		t.Skip("KBE_TEST_DSC_URL not configured")
	}
	r, err := NewDSCReader(DSCConfig{Enabled: true, URL: url, APIKey: os.Getenv("KBE_TEST_DSC_KEY"), InlineMaxBytes: 128, StreamMaxBytes: 65536})
	require.NoError(t, err)
	for _, stream := range []bool{false, true} {
		content := []byte("Synthetic KBE DSC contract document")
		req := &types.ReadRequest{TenantID: 42, KnowledgeBaseID: "synthetic", KnowledgeID: "document", FileName: "example.txt", FileType: "txt", FileContent: content}
		if stream {
			req.SyncLogID = "sync"
			req.FileContent = nil
			req.OpenStream = func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }
		}
		out, err := r.Read(context.Background(), req)
		require.NoError(t, err)
		require.Empty(t, out.Error)
		require.Contains(t, out.MarkdownContent, "Synthetic KBE DSC contract document")
		require.NotEmpty(t, out.Metadata["extraction_id"])
	}
}

func TestDSCReadResultUsesOriginalCoordinates(t *testing.T) {
	out := dscExtractionResponse{
		ContentSHA256: strings.Repeat("a", 64),
		Blocks: []dscBlock{
			{BlockID: "heading", Kind: "heading", Text: " 报告📋 ", StructurePath: []string{"报告📋"},
				Metadata: map[string]any{"heading_level": 2.0, "docx_body_block": 1.0}},
			{BlockID: "empty", Kind: "paragraph", Text: " "},
			{BlockID: "legacy", Kind: "paragraph", Text: "相同", Metadata: map[string]any{"paragraph_index": 1.0}},
			{BlockID: "body", Kind: "paragraph", Text: "相同", Metadata: map[string]any{"docx_body_block": 5.0}},
			{BlockID: "table", Kind: "table", Text: "|甲|42|", Metadata: map[string]any{"docx_body_block": 6.0}},
		},
	}
	got := buildDSCReadResult(&out, nil, "docx")
	assert.Equal(t, "## 报告📋\n\n相同\n\n相同\n\n|甲|42|", got.MarkdownContent)
	require.Len(t, got.SourceBlocks, 3)
	chars := []rune(got.MarkdownContent)
	for i, want := range []struct {
		start, block int
		id, text     string
	}{
		{3, 1, "heading", "报告📋"}, {12, 5, "body", "相同"}, {16, 6, "table", "|甲|42|"},
	} {
		b := got.SourceBlocks[i]
		assert.Equal(t, want.start, b.Start)
		assert.Equal(t, want.text, string(chars[b.Start:b.End]))
		assert.Equal(t, want.id, b.Locator.SourceID)
		assert.Equal(t, want.block, b.Locator.Block)
		assert.Equal(t, "exact", b.Locator.Mapping)
	}
	assert.Equal(t, "报告📋", got.SourceBlocks[0].Locator.Title)
	out.ContentSHA256 = ""
	assert.Empty(t, buildDSCReadResult(&out, nil, "docx").SourceBlocks)
}

func TestDSCPageSlideAndTextLocators(t *testing.T) {
	first := 0
	negative := -1
	block := dscBlock{BlockID: "source", Kind: "image", Text: "文字", Page: &first}
	out := dscExtractionResponse{ContentSHA256: strings.Repeat("a", 64), Blocks: []dscBlock{block}}
	pdf := buildDSCReadResult(&out, nil, "pdf")
	require.Len(t, pdf.SourceBlocks, 1)
	loc := pdf.SourceBlocks[0].Locator
	assert.Equal(t, 1, loc.Page)
	assert.Empty(t, loc.BBox)
	assert.Equal(t, "exact", loc.Mapping) // verified page, without invented geometry
	assert.Equal(t, types.SourceLocators{loc}, pdf.ImageRefs[0].SourceLocators)
	out.Blocks[0].Metadata = map[string]any{"docx_body_block": 4.0}
	wordImage := buildDSCReadResult(&out, nil, "docx")
	require.Empty(t, wordImage.SourceBlocks)
	require.Len(t, wordImage.ImageRefs[0].SourceLocators, 1)
	assert.Equal(t, 4, wordImage.ImageRefs[0].SourceLocators[0].Block)
	second := 1
	out.Blocks = append(out.Blocks, dscBlock{BlockID: "second", Kind: "paragraph", Text: block.Text, Page: &second})
	pages := buildDSCReadResult(&out, nil, "pdf").SourceBlocks
	require.Len(t, pages, 2)
	assert.Equal(t, 2, pages[1].Locator.Page)
	assert.Empty(t, pages[1].Locator.BBox)
	out.Blocks = out.Blocks[:1]
	out.Blocks[0].Page = &negative
	assert.Empty(t, buildDSCReadResult(&out, nil, "pdf").SourceBlocks)
	assert.Empty(t, buildDSCReadResult(&out, nil, "png").ImageRefs[0].SourceLocators)

	out.Blocks[0] = dscBlock{BlockID: "slide", Kind: "paragraph", Text: "一", Metadata: map[string]any{"slide": 0.0}}
	pptx := buildDSCReadResult(&out, nil, "pptx")
	require.Len(t, pptx.SourceBlocks, 1)
	assert.Equal(t, 1, pptx.SourceBlocks[0].Locator.Slide)
	out.Blocks[0].Metadata["slide"] = 1.5
	assert.Empty(t, buildDSCReadResult(&out, nil, "pptx").SourceBlocks)

	out.Blocks[0] = dscBlock{BlockID: "title", Kind: "heading", Text: "猫📋", Metadata: map[string]any{"heading_level": 1.0, "source_start": 5.0, "source_end": 7.0}}
	md := buildDSCReadResult(&out, nil, "md")
	require.Len(t, md.SourceBlocks, 1)
	assert.Equal(t, 2, md.SourceBlocks[0].Start)
	assert.Equal(t, 4, md.SourceBlocks[0].End)
	assert.Equal(t, 5, md.SourceBlocks[0].Locator.Start)
	assert.Equal(t, 7, md.SourceBlocks[0].Locator.End)
	out.Blocks[0].Metadata["source_end"] = 11.0
	assert.Empty(t, buildDSCReadResult(&out, nil, "md").SourceBlocks)
}

func TestDSCReaderRejectsChangedRevision(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		require.NoError(t, err)
		_ = json.NewEncoder(w).Encode(dscExtractionResponse{ContentSHA256: strings.Repeat("a", 64)})
	}))
	defer srv.Close()
	reader, err := NewDSCReader(DSCConfig{Enabled: true, URL: srv.URL, InlineMaxBytes: 4, StreamMaxBytes: 32})
	require.NoError(t, err)
	for _, data := range []string{"内", "streamed data"} {
		_, err := reader.Read(context.Background(), &types.ReadRequest{FileName: "small.docx", FileContent: []byte(data)})
		require.ErrorContains(t, err, "different source revision")
	}
}
