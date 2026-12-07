package docparser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

const (
	dscExtractionsPath       = "/api/v2/document-processing/extractions"
	dscExtractionsStreamPath = "/api/v2/document-processing/extractions/stream"

	defaultDSCTimeout         = 180 * time.Second
	defaultDSCInlineMaxBytes  = int64(4 * 1024 * 1024)  // 4 MiB
	defaultDSCStreamMaxBytes  = int64(50 * 1024 * 1024) // 50 MiB
	defaultDSCRetryAfter      = 5 * time.Second
	defaultDSCShortBurstMax   = 3 * time.Second
	defaultDSCShortBurstTries = 2
	dscStreamCopyBufferSize   = 64 * 1024
	maxDSCErrorBodyBytes      = 16 * 1024
)

var dscSupportedFormats = []string{
	"pdf", "docx", "doc", "csv", "xlsx", "xls", "pptx", "ppt",
	"html", "htm", "txt", "md", "markdown",
	"png", "jpg", "jpeg", "webp",
}

var dscSupportedFormatSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(dscSupportedFormats))
	for _, ft := range dscSupportedFormats {
		m[ft] = struct{}{}
	}
	return m
}()

func isDSCSupportedFormat(ft string) bool {
	_, ok := dscSupportedFormatSet[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ft), "."))]
	return ok
}

// DSCConfig holds trusted server-side settings for DSC Document Processing V2.
// Never populated from tenant-editable ParserEngineOverrides.
type DSCConfig struct {
	Enabled        bool
	URL            string
	APIKey         string
	Timeout        time.Duration
	InlineMaxBytes int64
	StreamMaxBytes int64
}

// IsEnabled reports whether DSC processing is enabled and has a non-empty URL.
func (c DSCConfig) IsEnabled() bool {
	return c.Enabled && strings.TrimSpace(c.URL) != ""
}

var (
	dscConfigMu   sync.RWMutex
	configuredDSC *DSCConfig
)

// ConfigureDSC sets the process-wide trusted server DSC configuration.
func ConfigureDSC(cfg DSCConfig) {
	norm := normalizeDSCConfig(cfg)
	dscConfigMu.Lock()
	configuredDSC = &norm
	dscConfigMu.Unlock()
}

// ResetDSCConfig clears the explicitly configured DSC config (reverting to env lookup).
// Primarily intended for tests.
func ResetDSCConfig() {
	dscConfigMu.Lock()
	configuredDSC = nil
	dscConfigMu.Unlock()
}

func normalizeDSCConfig(cfg DSCConfig) DSCConfig {
	cfg.URL = strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultDSCTimeout
	}
	if cfg.InlineMaxBytes <= 0 {
		cfg.InlineMaxBytes = defaultDSCInlineMaxBytes
	}
	if cfg.StreamMaxBytes <= 0 {
		cfg.StreamMaxBytes = defaultDSCStreamMaxBytes
	}
	return cfg
}

// ResolveDSCConfig returns the active trusted DSC config, falling back to
// DSC_DOCUMENT_PROCESSING_* environment variables when ConfigureDSC has not
// been called.
func ResolveDSCConfig() DSCConfig {
	dscConfigMu.RLock()
	cfgPtr := configuredDSC
	dscConfigMu.RUnlock()
	if cfgPtr != nil {
		return *cfgPtr
	}

	var cfg DSCConfig
	if rawURL := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_URL")); rawURL != "" {
		cfg.URL = strings.TrimRight(rawURL, "/")
		cfg.Enabled = true
	}
	if rawEnabled := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_ENABLED")); rawEnabled != "" {
		if b, err := strconv.ParseBool(rawEnabled); err == nil {
			cfg.Enabled = b
		}
	}
	cfg.APIKey = strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_API_KEY"))
	if rawTimeout := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_TIMEOUT_S")); rawTimeout != "" {
		if sec, err := strconv.Atoi(rawTimeout); err == nil && sec > 0 {
			cfg.Timeout = time.Duration(sec) * time.Second
		}
	}
	if rawInline := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_INLINE_MAX_BYTES")); rawInline != "" {
		if n, err := strconv.ParseInt(rawInline, 10, 64); err == nil && n > 0 {
			cfg.InlineMaxBytes = n
		}
	}
	if rawStream := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_STREAM_MAX_BYTES")); rawStream != "" {
		if n, err := strconv.ParseInt(rawStream, 10, 64); err == nil && n > 0 {
			cfg.StreamMaxBytes = n
		}
	}
	return normalizeDSCConfig(cfg)
}

// ErrDocParserRateLimited signals HTTP 429/503 backpressure from DSC so Asynq
// RetryDelayFunc can reschedule after RetryAfter without burning worker slots.
type ErrDocParserRateLimited struct {
	StatusCode int
	RetryAfter time.Duration
	ErrorCode  string
	Message    string
}

func (e *ErrDocParserRateLimited) Error() string {
	if e == nil {
		return "dsc rate limited"
	}
	if e.RetryAfter > 0 {
		return fmt.Sprintf("dsc rate limited (status=%d code=%s retry_after=%s): %s",
			e.StatusCode, e.ErrorCode, e.RetryAfter, e.Message)
	}
	return fmt.Sprintf("dsc rate limited (status=%d code=%s): %s",
		e.StatusCode, e.ErrorCode, e.Message)
}

// DSCReader implements interfaces.DocReader against DSC V2 stateless document processing.
type DSCReader struct {
	cfg               DSCConfig
	client            *http.Client
	shortBurstMaxWait time.Duration
	shortBurstRetries int
}

// NewDSCReader creates a DSCReader using trusted server config.
// Intentionally uses a standard http.Client rather than SSRFSafeHTTPClient
// because the DSC endpoint is a trusted internal service configured by the operator.
func NewDSCReader(cfg DSCConfig) (*DSCReader, error) {
	cfg = normalizeDSCConfig(cfg)
	if !cfg.IsEnabled() {
		return nil, fmt.Errorf("DSC document processing service not configured")
	}
	return &DSCReader{
		cfg: cfg,
		client: &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		shortBurstMaxWait: defaultDSCShortBurstMax,
		shortBurstRetries: defaultDSCShortBurstTries,
	}, nil
}

type dscSourceRef struct {
	Scheme            string `json:"scheme"`
	Bucket            string `json:"bucket,omitempty"`
	ObjectKey         string `json:"object_key,omitempty"`
	PresignedURL      string `json:"presigned_url,omitempty"`
	ExpectedSizeBytes int64  `json:"expected_size_bytes,omitempty"`
}

type dscExtractionOptions struct {
	Priority       string `json:"priority,omitempty"`
	OCRMode        string `json:"ocr_mode,omitempty"`
	PreserveTables bool   `json:"preserve_tables"`
	TableFormat    string `json:"table_format,omitempty"`
}

type dscExtractionMetadata struct {
	SchemaVersion   string                `json:"schema_version"`
	RequestID       string                `json:"request_id"`
	TenantID        string                `json:"tenant_id"`
	WorkspaceID     string                `json:"workspace_id"`
	KnowledgeItemID string                `json:"knowledge_item_id"`
	IngestionJobID  string                `json:"ingestion_job_id"`
	SourceURI       string                `json:"source_uri"`
	FileName        string                `json:"file_name"`
	MediaType       string                `json:"media_type"`
	ContentSHA256   string                `json:"content_sha256,omitempty"`
	Options         *dscExtractionOptions `json:"options,omitempty"`
}

type dscExtractionJSONRequest struct {
	SchemaVersion   string                `json:"schema_version"`
	RequestID       string                `json:"request_id"`
	TenantID        string                `json:"tenant_id"`
	WorkspaceID     string                `json:"workspace_id"`
	KnowledgeItemID string                `json:"knowledge_item_id"`
	IngestionJobID  string                `json:"ingestion_job_id"`
	SourceURI       string                `json:"source_uri"`
	FileName        string                `json:"file_name"`
	MediaType       string                `json:"media_type"`
	ContentSHA256   string                `json:"content_sha256,omitempty"`
	ContentB64      *string               `json:"content_b64"`
	SourceRef       *dscSourceRef         `json:"source_ref,omitempty"`
	Options         *dscExtractionOptions `json:"options,omitempty"`
}

type dscBlock struct {
	BlockID       string         `json:"block_id"`
	Kind          string         `json:"kind"`
	Text          string         `json:"text"`
	StructurePath []string       `json:"structure_path,omitempty"`
	Page          *int           `json:"page,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

type dscExtractionResponse struct {
	SchemaVersion        string     `json:"schema_version"`
	RequestID            string     `json:"request_id"`
	Processor            string     `json:"processor"`
	ExtractionID         string     `json:"extraction_id"`
	TenantID             string     `json:"tenant_id"`
	WorkspaceID          string     `json:"workspace_id"`
	KnowledgeItemID      string     `json:"knowledge_item_id"`
	IngestionJobID       string     `json:"ingestion_job_id"`
	SourceURI            string     `json:"source_uri"`
	Title                string     `json:"title"`
	ContentSHA256        string     `json:"content_sha256"`
	CacheHit             *bool      `json:"cache_hit,omitempty"`
	PoolUsed             string     `json:"pool_used,omitempty"`
	ParserProfileVersion string     `json:"parser_profile_version,omitempty"`
	Blocks               []dscBlock `json:"blocks"`
}

type dscErrorResponse struct {
	ErrorCode string `json:"error_code"`
	Detail    any    `json:"detail"`
	Message   string `json:"message"`
}

func dscUUIDv5(value string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(value)).String()
}

func resolveDSCRequestIDs(req *types.ReadRequest) (reqID, tenantUUID, workspaceUUID, itemUUID, jobUUID string) {
	reqID = strings.TrimSpace(req.RequestID)
	if reqID == "" {
		if req.KnowledgeID != "" {
			reqID = "kb-doc:" + req.KnowledgeID
		} else {
			reqID = "kb-doc:" + uuid.NewString()
		}
	}
	tenantUUID = dscUUIDv5(fmt.Sprintf("kbengine:tenant:%d", req.TenantID))
	workspaceUUID = dscUUIDv5(fmt.Sprintf("kbengine:kb:%s", req.KnowledgeBaseID))
	itemUUID = dscUUIDv5(fmt.Sprintf("kbengine:knowledge:%s", req.KnowledgeID))
	jobKey := strings.TrimSpace(req.SyncLogID)
	if jobKey == "" {
		jobKey = reqID
	}
	jobUUID = dscUUIDv5(fmt.Sprintf("kbengine:job:%s", jobKey))
	return reqID, tenantUUID, workspaceUUID, itemUUID, jobUUID
}

func dscPriority(req *types.ReadRequest) string {
	if strings.TrimSpace(req.SyncLogID) != "" || strings.TrimSpace(req.DataSourceID) != "" {
		return "batch"
	}
	return "interactive"
}

func dscSourceURI(req *types.ReadRequest) string {
	if u := strings.TrimSpace(req.URL); u != "" {
		return u
	}
	if p := strings.TrimSpace(req.FilePath); p != "" {
		return p
	}
	if n := strings.TrimSpace(req.FileName); n != "" {
		return n
	}
	return "kbengine://document/" + req.KnowledgeID
}

func dscFileType(fileName, fileType string) string {
	ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(fileType), "."))
	if ext == "" && fileName != "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
	}
	return ext
}

func dscMediaType(fileName, fileType string) string {
	ext := dscFileType(fileName, fileType)
	switch ext {
	case "md", "markdown":
		return "text/markdown"
	case "txt":
		return "text/plain"
	case "csv":
		return "text/csv"
	case "html", "htm":
		return "text/html"
	case "pdf":
		return "application/pdf"
	case "doc":
		return "application/msword"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "xls":
		return "application/vnd.ms-excel"
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "ppt":
		return "application/vnd.ms-powerpoint"
	case "pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	}
	if ext != "" {
		if mt := mime.TypeByExtension("." + ext); mt != "" {
			if semi := strings.IndexByte(mt, ';'); semi > 0 {
				return strings.TrimSpace(mt[:semi])
			}
			return mt
		}
	}
	return "application/octet-stream"
}

func parseDSCSourceRef(storageKey string, fileSize int64) (*dscSourceRef, error) {
	key := strings.TrimSpace(storageKey)
	if key == "" {
		return nil, fmt.Errorf("empty storage key")
	}
	if _, inner, ok := types.ParseStorageBackendPath(key); ok {
		key = inner
	}
	if strings.HasPrefix(key, "https://") || strings.HasPrefix(key, "http://") {
		ref := &dscSourceRef{
			Scheme:       "presigned_https",
			PresignedURL: key,
		}
		if fileSize > 0 {
			ref.ExpectedSizeBytes = fileSize
		}
		return ref, nil
	}
	if strings.HasPrefix(key, "s3://") || strings.HasPrefix(key, "minio://") {
		u, err := url.Parse(key)
		if err != nil {
			return nil, fmt.Errorf("invalid storage URI %q: %w", key, err)
		}
		bucket := u.Host
		objKey := strings.TrimPrefix(u.Path, "/")
		if bucket == "" || objKey == "" {
			return nil, fmt.Errorf("storage URI %q missing bucket or object key", key)
		}
		ref := &dscSourceRef{
			Scheme:    "s3",
			Bucket:    bucket,
			ObjectKey: objKey,
		}
		if fileSize > 0 {
			ref.ExpectedSizeBytes = fileSize
		}
		return ref, nil
	}
	bucket := strings.TrimSpace(os.Getenv("DSC_DOCUMENT_PROCESSING_S3_BUCKET"))
	if bucket == "" {
		bucket = strings.TrimSpace(os.Getenv("S3_BUCKET_NAME"))
	}
	if bucket == "" {
		bucket = strings.TrimSpace(os.Getenv("MINIO_BUCKET_NAME"))
	}
	ref := &dscSourceRef{
		Scheme:    "s3",
		Bucket:    bucket,
		ObjectKey: strings.TrimPrefix(key, "/"),
	}
	if fileSize > 0 {
		ref.ExpectedSizeBytes = fileSize
	}
	return ref, nil
}

func (c *DSCReader) Read(ctx context.Context, req *types.ReadRequest) (*types.ReadResult, error) {
	if req == nil {
		return nil, fmt.Errorf("read request is nil")
	}
	if !c.cfg.IsEnabled() {
		return nil, fmt.Errorf("DSC document processing service not configured")
	}

	inlineMax := c.cfg.InlineMaxBytes
	if inlineMax <= 0 {
		inlineMax = defaultDSCInlineMaxBytes
	}
	streamMax := c.cfg.StreamMaxBytes
	if streamMax <= 0 {
		streamMax = defaultDSCStreamMaxBytes
	}

	// Decide transport tier:
	// 1) source_ref: StorageKey configured and file exceeds streamMax (or no bytes/stream provided)
	// 2) stream:     OpenStream provided (or FileContent > inlineMax && <= streamMax)
	// 3) inline:     FileContent <= inlineMax
	useSourceRef := req.StorageKey != "" &&
		(req.FileSize > streamMax || (len(req.FileContent) == 0 && req.OpenStream == nil))
	if !useSourceRef && req.OpenStream == nil && int64(len(req.FileContent)) > streamMax {
		if req.StorageKey != "" {
			useSourceRef = true
		} else {
			return nil, fmt.Errorf("file size %d exceeds DSC stream limit %d and no storage_key is configured",
				len(req.FileContent), streamMax)
		}
	}
	if !useSourceRef && req.FileSize > streamMax && req.StorageKey == "" {
		return nil, fmt.Errorf("file size %d exceeds DSC stream limit %d and no storage_key is configured",
			req.FileSize, streamMax)
	}

	// If OpenStream is given for a known-small file and FileContent is empty, keep
	// inline path only if FileContent is already populated; otherwise stream via multipart.
	useStream := !useSourceRef && (req.OpenStream != nil || int64(len(req.FileContent)) > inlineMax)
	if !useSourceRef && !useStream && len(req.FileContent) == 0 {
		return &types.ReadResult{Error: "no file content or stream provided"}, nil
	}

	for attempt := 0; ; attempt++ {
		var (
			result *types.ReadResult
			err    error
		)
		switch {
		case useSourceRef:
			result, err = c.doSourceRefExtraction(ctx, req)
		case useStream:
			result, err = c.doStreamExtraction(ctx, req, streamMax)
		default:
			result, err = c.doInlineExtraction(ctx, req)
		}
		if err == nil {
			return result, nil
		}

		var rateErr *ErrDocParserRateLimited
		if !errors.As(err, &rateErr) {
			return nil, err
		}
		wait := rateErr.RetryAfter
		if wait <= 0 {
			wait = defaultDSCRetryAfter
		}
		if attempt >= c.shortBurstRetries || wait > c.shortBurstMaxWait {
			return nil, err
		}
		jittered := applyFullJitter(wait)
		logger.Warnf(ctx, "[DSC] rate limited (status=%d retry_after=%s), sleeping %s before burst retry %d/%d",
			rateErr.StatusCode, wait, jittered, attempt+1, c.shortBurstRetries)
		timer := time.NewTimer(jittered)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func applyFullJitter(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	// [0.5x, 1.5x] jitter
	factor := 0.5 + rand.Float64()
	d := time.Duration(float64(base) * factor)
	if d < 10*time.Millisecond {
		d = 10 * time.Millisecond
	}
	return d
}

func dscFileSizeBytes(req *types.ReadRequest) int64 {
	if req == nil {
		return 0
	}
	if len(req.FileContent) > 0 {
		return int64(len(req.FileContent))
	}
	if req.FileSize > 0 {
		return req.FileSize
	}
	return 0
}

func (c *DSCReader) applyCommonHeaders(h http.Header, req *types.ReadRequest, reqID, tenantUUID, itemUUID, shaHex string) {
	if c.cfg.APIKey != "" {
		h.Set("X-API-Key", c.cfg.APIKey)
	}
	h.Set("X-Request-ID", reqID)
	h.Set("X-Priority", dscPriority(req))
	h.Set("X-Caller-Service", "kb-engine")
	h.Set("X-Processing-Pool", "auto")
	if req != nil {
		if ext := dscFileType(req.FileName, req.FileType); ext != "" {
			h.Set("X-File-Ext", ext)
		}
		if sizeBytes := dscFileSizeBytes(req); sizeBytes > 0 {
			h.Set("X-File-Size-Bytes", strconv.FormatInt(sizeBytes, 10))
		}
	}

	idemKey := reqID
	if shaHex != "" {
		idemKey = fmt.Sprintf("kbe:%s:%s:%s", tenantUUID, itemUUID, shaHex)
	}
	h.Set("Idempotency-Key", idemKey)
}

func (c *DSCReader) doInlineExtraction(ctx context.Context, req *types.ReadRequest) (*types.ReadResult, error) {
	reqID, tenantUUID, workspaceUUID, itemUUID, jobUUID := resolveDSCRequestIDs(req)
	sum := sha256.Sum256(req.FileContent)
	shaHex := hex.EncodeToString(sum[:])
	encoded := base64.StdEncoding.EncodeToString(req.FileContent)

	payload := dscExtractionJSONRequest{
		SchemaVersion:   "2.0",
		RequestID:       reqID,
		TenantID:        tenantUUID,
		WorkspaceID:     workspaceUUID,
		KnowledgeItemID: itemUUID,
		IngestionJobID:  jobUUID,
		SourceURI:       dscSourceURI(req),
		FileName:        req.FileName,
		MediaType:       dscMediaType(req.FileName, req.FileType),
		ContentSHA256:   shaHex,
		ContentB64:      &encoded,
		Options: &dscExtractionOptions{
			Priority:       dscPriority(req),
			OCRMode:        "auto",
			PreserveTables: true,
			TableFormat:    "markdown",
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal DSC extraction request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+dscExtractionsPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build DSC extraction request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.ContentLength = int64(len(bodyBytes))
	c.applyCommonHeaders(httpReq.Header, req, reqID, tenantUUID, itemUUID, shaHex)

	return c.executeDSCRequest(httpReq, req, shaHex)
}

func (c *DSCReader) doSourceRefExtraction(ctx context.Context, req *types.ReadRequest) (*types.ReadResult, error) {
	if digest, err := hex.DecodeString(req.ContentSHA256); err != nil || len(digest) != sha256.Size {
		return nil, errors.New("source reference requires SHA-256 digest")
	}
	sourceRef, err := parseDSCSourceRef(req.StorageKey, req.FileSize)
	if err != nil {
		return nil, err
	}
	reqID, tenantUUID, workspaceUUID, itemUUID, jobUUID := resolveDSCRequestIDs(req)
	payload := dscExtractionJSONRequest{
		SchemaVersion:   "2.0",
		RequestID:       reqID,
		TenantID:        tenantUUID,
		WorkspaceID:     workspaceUUID,
		KnowledgeItemID: itemUUID,
		IngestionJobID:  jobUUID,
		SourceURI:       dscSourceURI(req),
		FileName:        req.FileName,
		MediaType:       dscMediaType(req.FileName, req.FileType),
		ContentB64:      nil, ContentSHA256: req.ContentSHA256,
		SourceRef: sourceRef,
		Options: &dscExtractionOptions{
			Priority:       dscPriority(req),
			OCRMode:        "auto",
			PreserveTables: true,
			TableFormat:    "markdown",
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal DSC source_ref request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+dscExtractionsPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build DSC source_ref request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.ContentLength = int64(len(bodyBytes))
	c.applyCommonHeaders(httpReq.Header, req, reqID, tenantUUID, itemUUID, "")

	return c.executeDSCRequest(httpReq, req, req.ContentSHA256)
}

func (c *DSCReader) doStreamExtraction(ctx context.Context, req *types.ReadRequest, streamMax int64) (*types.ReadResult, error) {
	var stream io.ReadCloser
	var err error
	if req.OpenStream != nil {
		stream, err = req.OpenStream(ctx)
		if err != nil {
			return nil, fmt.Errorf("open stream for DSC upload: %w", err)
		}
	} else {
		stream = io.NopCloser(bytes.NewReader(req.FileContent))
	}

	reqID, tenantUUID, workspaceUUID, itemUUID, jobUUID := resolveDSCRequestIDs(req)
	meta := dscExtractionMetadata{
		SchemaVersion:   "2.0",
		RequestID:       reqID,
		TenantID:        tenantUUID,
		WorkspaceID:     workspaceUUID,
		KnowledgeItemID: itemUUID,
		IngestionJobID:  jobUUID,
		SourceURI:       dscSourceURI(req),
		FileName:        req.FileName,
		MediaType:       dscMediaType(req.FileName, req.FileType),
		Options: &dscExtractionOptions{
			Priority:       dscPriority(req),
			OCRMode:        "auto",
			PreserveTables: true,
			TableFormat:    "markdown",
		},
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		_ = stream.Close()
		return nil, fmt.Errorf("marshal DSC stream metadata: %w", err)
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	digestReady := make(chan string, 1)
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	fileName := req.FileName
	if strings.TrimSpace(fileName) == "" {
		fileName = "document"
	}

	go func() {
		defer func() {
			_ = stream.Close()
		}()
		metaPart, partErr := mw.CreateFormField("metadata")
		if partErr != nil {
			_ = pw.CloseWithError(partErr)
			return
		}
		if _, partErr = metaPart.Write(metaBytes); partErr != nil {
			_ = pw.CloseWithError(partErr)
			return
		}

		filePart, partErr := mw.CreateFormFile("file", fileName)
		if partErr != nil {
			_ = pw.CloseWithError(partErr)
			return
		}

		hasher := sha256.New()
		buf := make([]byte, dscStreamCopyBufferSize)
		var total int64
		for {
			n, readErr := stream.Read(buf)
			if n > 0 {
				total += int64(n)
				if streamMax > 0 && total > streamMax {
					_ = pw.CloseWithError(fmt.Errorf("streamed file exceeds DSC max stream limit (%d bytes)", streamMax))
					return
				}
				if _, wErr := hasher.Write(buf[:n]); wErr != nil {
					_ = pw.CloseWithError(wErr)
					return
				}
				if _, wErr := filePart.Write(buf[:n]); wErr != nil {
					_ = pw.CloseWithError(wErr)
					return
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				_ = pw.CloseWithError(readErr)
				return
			}
		}
		digestReady <- hex.EncodeToString(hasher.Sum(nil))
		if closeErr := mw.Close(); closeErr != nil {
			_ = pw.CloseWithError(closeErr)
			return
		}
		_ = pw.Close()
	}()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+dscExtractionsStreamPath, pr)
	if err != nil {
		_ = pr.Close()
		return nil, fmt.Errorf("build DSC stream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", contentType)
	c.applyCommonHeaders(httpReq.Header, req, reqID, tenantUUID, itemUUID, "")

	result, err := c.executeDSCRequest(httpReq, req, "")
	if err != nil || result.Error != "" {
		return result, err
	}
	select {
	case digest := <-digestReady:
		return verifyDSCContent(result, digest)
	default:
		return nil, errors.New("DSC returned success before receiving the complete file")
	}
}

func (c *DSCReader) executeDSCRequest(httpReq *http.Request, req *types.ReadRequest, expectedDigest string) (*types.ReadResult, error) {
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("DSC HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		retryAfter := parseRetryAfterHeader(resp.Header.Get("Retry-After"))
		errCode, errMsg := parseDSCErrorBody(resp.Body)
		return nil, &ErrDocParserRateLimited{
			StatusCode: resp.StatusCode,
			RetryAfter: retryAfter,
			ErrorCode:  errCode,
			Message:    errMsg,
		}
	}

	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge ||
		resp.StatusCode == http.StatusUnprocessableEntity {
		errCode, errMsg := parseDSCErrorBody(resp.Body)
		msg := fmt.Sprintf("DSC rejected document (status=%d", resp.StatusCode)
		if errCode != "" {
			msg += ", code=" + errCode
		}
		msg += ")"
		if errMsg != "" {
			msg += ": " + errMsg
		}
		return &types.ReadResult{Error: msg}, nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errCode, errMsg := parseDSCErrorBody(resp.Body)
		return nil, fmt.Errorf("DSC HTTP status %d (code=%s): %s", resp.StatusCode, errCode, errMsg)
	}

	bodyBytes, err := readCapped(resp.Body, maxResultResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("read DSC response: %w", err)
	}
	var out dscExtractionResponse
	if err := json.Unmarshal(bodyBytes, &out); err != nil {
		return nil, fmt.Errorf("decode DSC response: %w", err)
	}

	result := buildDSCReadResult(&out, resp.Header, dscFileType(req.FileName, req.FileType))
	return verifyDSCContent(result, expectedDigest)
}

func verifyDSCContent(result *types.ReadResult, expectedDigest string) (*types.ReadResult, error) {
	if received := result.Metadata["content_sha256"]; received != "" && expectedDigest != "" && !strings.EqualFold(received, expectedDigest) {
		return nil, errors.New("DSC extraction refers to a different source revision")
	}
	return result, nil
}

func parseRetryAfterHeader(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultDSCRetryAfter
	}
	if sec, err := strconv.Atoi(raw); err == nil {
		if sec <= 0 {
			return time.Second
		}
		return time.Duration(sec) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil {
		d := time.Until(at)
		if d <= 0 {
			return time.Second
		}
		return d
	}
	return defaultDSCRetryAfter
}

func parseDSCErrorBody(r io.Reader) (code, message string) {
	body, _ := io.ReadAll(io.LimitReader(r, maxDSCErrorBodyBytes))
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "", ""
	}
	var parsed dscErrorResponse
	if err := json.Unmarshal(body, &parsed); err == nil {
		code = strings.TrimSpace(parsed.ErrorCode)
		message = strings.TrimSpace(parsed.Message)
		if message == "" && parsed.Detail != nil {
			switch v := parsed.Detail.(type) {
			case string:
				message = v
			case map[string]any:
				if c, ok := v["error_code"].(string); ok && code == "" {
					code = c
				}
				if m, ok := v["message"].(string); ok {
					message = m
				} else if m, ok := v["error"].(string); ok {
					message = m
				}
			}
		}
		if message != "" || code != "" {
			return code, message
		}
	}
	return "", trimmed
}

func buildDSCReadResult(out *dscExtractionResponse, headers http.Header, fileType string) *types.ReadResult {
	meta := make(map[string]string)
	if out.ExtractionID != "" {
		meta["extraction_id"] = out.ExtractionID
	}
	poolUsed := strings.TrimSpace(headers.Get("X-DSC-Pool"))
	if poolUsed == "" {
		poolUsed = strings.TrimSpace(out.PoolUsed)
	}
	if poolUsed != "" {
		meta["pool_used"] = poolUsed
	}
	cacheHeader := strings.TrimSpace(headers.Get("X-DSC-Cache"))
	if cacheHeader != "" {
		if strings.EqualFold(cacheHeader, "HIT") {
			meta["cache_hit"] = "true"
		} else {
			meta["cache_hit"] = "false"
		}
		meta["dsc_cache"] = strings.ToUpper(cacheHeader)
	} else if out.CacheHit != nil {
		meta["cache_hit"] = strconv.FormatBool(*out.CacheHit)
	}
	if ver := strings.TrimSpace(headers.Get("X-DSC-Parser-Version")); ver != "" {
		meta["parser_profile_version"] = ver
	} else if out.ParserProfileVersion != "" {
		meta["parser_profile_version"] = out.ParserProfileVersion
	}
	if out.Title != "" {
		meta["title"] = out.Title
	}
	if out.ContentSHA256 != "" {
		meta["content_sha256"] = out.ContentSHA256
	}
	if out.Processor != "" {
		meta["processor"] = out.Processor
	}

	var markdown strings.Builder
	var blocks []types.SourceBlock
	var imageRefs []types.ImageRef
	offset := 0
	for idx, b := range out.Blocks {
		text := strings.TrimSpace(b.Text)
		loc := dscBlockLocator(fileType, b, out.ContentSHA256, text)
		prefix := ""
		switch strings.ToLower(strings.TrimSpace(b.Kind)) {
		case "heading":
			if level := headingLevelFromMeta(b.Metadata); level >= 1 && level <= 6 && !strings.HasPrefix(text, "#") {
				prefix = strings.Repeat("#", level) + " "
			}
		case "image":
			ref := imageRefFromDSCBlock(idx, b)
			if loc.Type != "" {
				ref.SourceLocators = types.SourceLocators{loc}
			}
			if ref.OriginalRef != "" || ref.Filename != "" || len(ref.ImageData) > 0 || ref.StorageKey != "" {
				imageRefs = append(imageRefs, ref)
			}
			if text == "" && ref.OriginalRef != "" {
				text = fmt.Sprintf("![%s](%s)", ref.Filename, ref.OriginalRef)
			}
			// A Word image has a body position, but generated captions and
			// placeholders are not quotations of its enclosing paragraph.
			if loc.Type == types.SourceLocatorDocx {
				loc = types.SourceLocator{}
			}
		}
		if text == "" {
			continue
		}
		if markdown.Len() > 0 {
			markdown.WriteString("\n\n")
			offset += 2
		}
		markdown.WriteString(prefix)
		offset += len(prefix) // generated Markdown heading markers are ASCII
		start := offset
		markdown.WriteString(text)
		offset += utf8.RuneCountInString(text)
		if loc.Type != "" {
			blocks = append(blocks, types.SourceBlock{Start: start, End: offset, Locator: loc})
		}
	}

	return &types.ReadResult{
		MarkdownContent: markdown.String(),
		SourceBlocks:    blocks,
		ImageRefs:       imageRefs,
		Metadata:        meta,
	}
}

// Positions must come from the original file. The ordinal of an extracted
// block and a paragraph's index within its section are not file coordinates.
func dscBlockLocator(fileType string, b dscBlock, digest, text string) types.SourceLocator {
	if b.BlockID == "" || digest == "" {
		return types.SourceLocator{}
	}
	loc := types.SourceLocator{SourceID: b.BlockID, Title: strings.Join(b.StructurePath, " > ")}
	switch fileType {
	case "docx":
		if block, ok := dscIndex(b.Metadata, "docx_body_block"); ok && block > 0 {
			loc.Type, loc.Block, loc.Mapping = types.SourceLocatorDocx, block, "exact"
		}
	case "pdf":
		if b.Page != nil && *b.Page >= 0 && *b.Page < math.MaxInt32 {
			loc.Type, loc.Page, loc.Mapping = types.SourceLocatorPDF, *b.Page+1, "exact"
		}
	case "pptx":
		if slide, ok := dscIndex(b.Metadata, "slide"); ok {
			loc.Type, loc.Slide, loc.Mapping = types.SourceLocatorSlide, slide+1, "exact"
		}
	case "txt", "md", "markdown":
		start, hasStart := dscIndex(b.Metadata, "source_start")
		end, hasEnd := dscIndex(b.Metadata, "source_end")
		if hasStart && hasEnd && end > start && end-start == utf8.RuneCountInString(text) {
			loc.Type, loc.Start, loc.End, loc.Mapping = types.SourceLocatorText, start, end, "exact"
		}
	}
	return loc
}

func dscIndex(meta map[string]any, key string) (int, bool) {
	n, ok := meta[key].(float64) // JSON numeric scalar, as decoded by encoding/json
	if !ok || n < 0 || n >= math.MaxInt32 || math.Trunc(n) != n {
		return 0, false
	}
	return int(n), true
}

func headingLevelFromMeta(meta map[string]any) int {
	if meta == nil {
		return 0
	}
	switch v := meta["heading_level"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	default:
		return 0
	}
}

func imageRefFromDSCBlock(idx int, b dscBlock) types.ImageRef {
	ref := types.ImageRef{}
	if b.Metadata != nil {
		if s, ok := b.Metadata["original_ref"].(string); ok {
			ref.OriginalRef = strings.TrimSpace(s)
		}
		if ref.OriginalRef == "" {
			if s, ok := b.Metadata["image_ref"].(string); ok {
				ref.OriginalRef = strings.TrimSpace(s)
			}
		}
		if ref.OriginalRef == "" {
			if s, ok := b.Metadata["url"].(string); ok {
				ref.OriginalRef = strings.TrimSpace(s)
			}
		}
		if s, ok := b.Metadata["filename"].(string); ok {
			ref.Filename = strings.TrimSpace(s)
		}
		if s, ok := b.Metadata["mime_type"].(string); ok {
			ref.MimeType = strings.TrimSpace(s)
		}
		if s, ok := b.Metadata["storage_key"].(string); ok {
			ref.StorageKey = strings.TrimSpace(s)
		}
		if rawB64, ok := b.Metadata["content_b64"].(string); ok && rawB64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(rawB64); err == nil {
				ref.ImageData = decoded
			}
		}
	}
	if ref.OriginalRef == "" && ref.Filename != "" {
		ref.OriginalRef = ref.Filename
	}
	if ref.OriginalRef == "" && b.BlockID != "" {
		ref.OriginalRef = b.BlockID
	}
	if ref.Filename == "" {
		if ref.OriginalRef != "" {
			ref.Filename = path.Base(ref.OriginalRef)
		} else {
			ref.Filename = fmt.Sprintf("image_%d.png", idx)
		}
	}
	return ref
}
