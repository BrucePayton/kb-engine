package docparser

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/infrastructure/docparser/anydoc"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func TestAnydocReaderRejectsUnsupportedFileType(t *testing.T) {
	_, err := NewAnydocReader(nil, nil).Read(context.Background(), &types.ReadRequest{
		FileName:    "photo.png",
		FileType:    "png",
		FileContent: []byte("not really a png"),
	})
	if err == nil {
		t.Fatal("Read succeeded for an unsupported file type, want an error")
	}
	if !strings.Contains(err.Error(), "png") {
		t.Errorf("error does not name the file type: %v", err)
	}
}

func TestAnydocReaderRejectsURLs(t *testing.T) {
	_, err := NewAnydocReader(nil, nil).Read(context.Background(), &types.ReadRequest{
		URL:      "https://example.com/report.docx",
		FileType: "docx",
	})
	if err == nil {
		t.Fatal("Read succeeded for a URL request, want an error")
	}
}

func TestNewAnydocReaderHonoursImageExtractionOverride(t *testing.T) {
	if !NewAnydocReader(nil, nil).extractImages {
		t.Error("image extraction is off by default, want on")
	}
	if NewAnydocReader(map[string]string{"anydoc_extract_images": "false"}, nil).extractImages {
		t.Error("image extraction stayed on after the override turned it off")
	}
}

func TestImageRefsFromAssetsMatchInPlaceMarkdownPaths(t *testing.T) {
	refs := imageRefsFromAssets([]anydoc.Asset{
		{Name: "image-1.png", MediaType: "image/png", Data: []byte("first")},
		{Name: "image-2.jpg", MediaType: "image/jpeg", Data: []byte("second")},
	})
	if len(refs) != 2 {
		t.Fatalf("got %d image refs, want 2", len(refs))
	}
	if refs[0].OriginalRef != "images/image-1.png" {
		t.Errorf("first OriginalRef = %q, want images/image-1.png", refs[0].OriginalRef)
	}
	if refs[1].MimeType != "image/jpeg" {
		t.Errorf("second mime type = %q, want image/jpeg", refs[1].MimeType)
	}
	if len(refs[0].ImageData) == 0 {
		t.Error("image ref carries no bytes")
	}
}

func TestImageRefsFromAssetsEmpty(t *testing.T) {
	if refs := imageRefsFromAssets(nil); refs != nil {
		t.Errorf("got %d image refs, want none", len(refs))
	}
}

func TestAnydocReaderFallsBackForScannedPDF(t *testing.T) {
	fallback := &stubDocReader{result: &types.ReadResult{
		MarkdownContent: "![page](images/page_1.jpg)",
		ImageRefs: []types.ImageRef{{
			Filename:    "page_1.jpg",
			OriginalRef: "images/page_1.jpg",
			ImageData:   []byte("jpeg"),
		}},
		Metadata: map[string]string{"image_source_type": "scanned_pdf"},
	}}
	result, err := NewAnydocReader(nil, fallback).readPDFFallback(context.Background(), &types.ReadRequest{
		FileName: "exam.pdf",
		FileType: "pdf",
	}, errors.New("PDF has no extractable text (Scanned, 5 pages): OCR is required"), "scanned_pdf")
	if err != nil {
		t.Fatalf("readScannedPDF: %v", err)
	}
	if !strings.Contains(result.MarkdownContent, "images/page_1.jpg") {
		t.Errorf("fallback markdown missing page image:\n%s", result.MarkdownContent)
	}
	if result.Metadata["anydoc_fallback"] != "scanned_pdf" {
		t.Errorf("anydoc_fallback = %q, want scanned_pdf", result.Metadata["anydoc_fallback"])
	}
	if result.Metadata["image_source_type"] != "scanned_pdf" {
		t.Errorf("image_source_type = %q, want scanned_pdf", result.Metadata["image_source_type"])
	}
	if fallback.got == nil || fallback.got.ParserEngine != BuiltinEngineName {
		t.Errorf("fallback request engine = %v, want builtin", fallback.got)
	}
}

func TestAnydocReaderScannedPDFWithoutFallbackKeepsError(t *testing.T) {
	_, err := NewAnydocReader(nil, nil).readPDFFallback(context.Background(), &types.ReadRequest{
		FileName: "exam.pdf",
	}, errors.New("PDF has no extractable text: OCR is required"), "scanned_pdf")
	if err == nil {
		t.Fatal("readScannedPDF succeeded without a fallback, want an error")
	}
	if !strings.Contains(err.Error(), "OCR is required") {
		t.Errorf("error does not mention OCR: %v", err)
	}
}

func TestAnydocReaderDisconnectedFallbackKeepsError(t *testing.T) {
	fallback := &disconnectedDocReader{}
	_, err := NewAnydocReader(nil, fallback).readPDFFallback(context.Background(), &types.ReadRequest{
		FileName: "exam.pdf",
	}, errors.New("PDF has no extractable text: OCR is required"), "scanned_pdf")
	if err == nil {
		t.Fatal("readScannedPDF succeeded with a disconnected fallback, want an error")
	}
	if !strings.Contains(err.Error(), "OCR is required") {
		t.Errorf("error does not mention OCR: %v", err)
	}
}

func TestAnydocReaderStructureFallbackPreservesPageClassification(t *testing.T) {
	for _, source := range []string{"pdf_text_layer", "mixed_pdf", ""} {
		t.Run(source, func(t *testing.T) {
			fallback := &stubDocReader{result: &types.ReadResult{
				MarkdownContent: "recovered text",
				Metadata:        map[string]string{"image_source_type": source},
			}}
			req := &types.ReadRequest{
				FileName:     "report.pdf",
				FileType:     "pdf",
				FileContent:  []byte("original bytes"),
				ParserEngine: AnydocEngineName,
			}
			result, err := NewAnydocReader(nil, fallback).readPDFFallback(
				context.Background(), req, errors.New("invalid PDF structure"), "invalid_structure")
			if err != nil {
				t.Fatal(err)
			}
			if result.Metadata["image_source_type"] != source ||
				result.Metadata["anydoc_fallback"] != "invalid_structure" {
				t.Fatalf("fallback metadata = %#v", result.Metadata)
			}
			if req.ParserEngine != AnydocEngineName || fallback.got.ParserEngine != BuiltinEngineName ||
				string(fallback.got.FileContent) != string(req.FileContent) || fallback.got == req {
				t.Fatalf("fallback mutated caller request or lost original bytes: %#v", fallback.got)
			}
		})
	}
}

func TestAnydocReaderStructureFallbackFailures(t *testing.T) {
	original := errors.New("invalid PDF structure")
	for _, tc := range []struct {
		name     string
		fallback interfaces.DocReader
		want     string
	}{
		{"missing", nil, original.Error()},
		{"disconnected", &disconnectedDocReader{}, original.Error()},
		{"error", &stubDocReader{err: errors.New("builtin failed")}, "builtin failed"},
		{"nil result", &stubDocReader{}, "returned no result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewAnydocReader(nil, tc.fallback).readPDFFallback(context.Background(),
				&types.ReadRequest{FileName: "report.pdf"}, original, "invalid_structure")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("fallback error = %v, want %q", err, tc.want)
			}
			if tc.fallback == nil && !errors.Is(err, original) {
				t.Fatalf("original conversion error was lost: %v", err)
			}
		})
	}
}

func TestAnydocReaderFallbackPreservesErrorClassification(t *testing.T) {
	for _, cause := range []error{context.Canceled, anydoc.ErrResourceLimit} {
		fallback := &stubDocReader{err: cause}
		_, err := NewAnydocReader(nil, fallback).readPDFFallback(context.Background(),
			&types.ReadRequest{FileName: "report.pdf"}, errors.New("invalid PDF structure"), "invalid_structure")
		if !errors.Is(err, cause) {
			t.Fatalf("fallback error = %v, want wrapped %v", err, cause)
		}
	}
}

func TestAnydocReaderReadFallsBackForMalformedPDF(t *testing.T) {
	if !anydoc.Available() {
		t.Skip("requires linked anydoc converter")
	}
	content := []byte("%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
	_, convertErr := anydoc.Convert(content, anydoc.Options{Format: "pdf"})
	if !anydoc.PDFInvalidStructure(convertErr) {
		t.Fatalf("fixture conversion error = %v, want malformed PDF", convertErr)
	}
	fallback := &stubDocReader{result: &types.ReadResult{MarkdownContent: "recovered"}}
	result, err := NewAnydocReader(nil, fallback).Read(context.Background(), &types.ReadRequest{
		FileName: "malformed.pdf", FileType: "pdf", FileContent: content,
	})
	if err != nil || result == nil || result.Metadata["anydoc_fallback"] != "invalid_structure" {
		t.Fatalf("Read() = %#v, %v", result, err)
	}
	if fallback.got == nil || string(fallback.got.FileContent) != string(content) {
		t.Fatal("Read did not hand the original PDF to the fallback")
	}
}

func TestAnydocReaderKingsoftFallbackRoutingAndGuards(t *testing.T) {
	for _, tc := range []struct {
		ft         string
		fileName   string
		wantEngine string
	}{
		{ft: "wps", fileName: "制度汇编.wps", wantEngine: BuiltinEngineName},
		{ft: "et", fileName: "预算表.et", wantEngine: BuiltinEngineName},
		{ft: "dps", fileName: "汇报材料.dps", wantEngine: "markitdown"},
	} {
		t.Run(tc.ft, func(t *testing.T) {
			fallback := &stubDocReader{result: &types.ReadResult{MarkdownContent: "parsed kingsoft"}}
			res, err := NewAnydocReader(nil, fallback).readKingsoftFallback(
				context.Background(),
				&types.ReadRequest{FileName: tc.fileName, FileType: tc.ft, FileContent: []byte("legacy")},
				tc.ft,
				errors.New("unrecognized container"),
			)
			if err != nil {
				t.Fatalf("readKingsoftFallback: %v", err)
			}
			if res.Metadata["anydoc_fallback"] != "kingsoft_format" || res.Metadata["parser"] != tc.wantEngine {
				t.Fatalf("unexpected metadata: %#v", res.Metadata)
			}
			if fallback.got == nil || fallback.got.ParserEngine != tc.wantEngine {
				t.Fatalf("fallback engine = %#v, want %q", fallback.got, tc.wantEngine)
			}
		})
	}

	for _, permanent := range []error{anydoc.ErrEncrypted, anydoc.ErrResourceLimit, anydoc.ErrUnavailable} {
		if shouldFallbackKingsoft(context.Background(), permanent) {
			t.Errorf("shouldFallbackKingsoft(%v) = true, want false", permanent)
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if shouldFallbackKingsoft(canceled, errors.New("malformed")) {
		t.Error("shouldFallbackKingsoft on canceled context = true, want false")
	}
}

type stubDocReader struct {
	got    *types.ReadRequest
	result *types.ReadResult
	err    error
}

func (s *stubDocReader) Read(_ context.Context, req *types.ReadRequest) (*types.ReadResult, error) {
	s.got = req
	return s.result, s.err
}

type disconnectedDocReader struct{}

func (disconnectedDocReader) Read(context.Context, *types.ReadRequest) (*types.ReadResult, error) {
	return nil, errors.New("should not be called")
}

func (disconnectedDocReader) IsConnected() bool { return false }

func buildTestOOXMLArchive(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", name, err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestAnydocReaderResourceLimitFallsBackToMarkItDownForDOCX(t *testing.T) {
	docxBytes := buildTestOOXMLArchive(t, map[string][]byte{
		"[Content_Types].xml": []byte(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`),
		"word/document.xml":   []byte(`<w:document><w:body><w:p><w:r><w:t>事故分析研判</w:t></w:r></w:p></w:body></w:document>`),
	})
	limitErr := fmt.Errorf("%w: resource limit exceeded (max_xml_nodes): part exceeds 2000000 xml nodes", anydoc.ErrResourceLimit)
	fallback := &stubDocReader{result: &types.ReadResult{
		MarkdownContent: "# 历史事故分析和未来风险趋势研判报告\n\n正文内容",
	}}
	req := &types.ReadRequest{
		FileName:     "历史事故分析和未来风险趋势研判报告-20250212VV.docx",
		FileType:     "docx",
		FileContent:  docxBytes,
		ParserEngine: AnydocEngineName,
	}
	res, err := NewAnydocReader(nil, fallback).readResourceLimitFallback(
		context.Background(), req, "docx", "docx", limitErr,
	)
	if err != nil {
		t.Fatalf("readResourceLimitFallback failed: %v", err)
	}
	if res.Metadata["anydoc_fallback"] != "resource_limit" || res.Metadata["parser"] != "markitdown" {
		t.Fatalf("unexpected fallback metadata: %#v", res.Metadata)
	}
	if fallback.got == nil || fallback.got.ParserEngine != "markitdown" {
		t.Fatalf("expected markitdown fallback engine, got %#v", fallback.got)
	}
}

func TestCompactDOCXInlineFormattingPreservesContentAndOtherParts(t *testing.T) {
	const (
		before    = `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:tbl><w:tr><w:tc><w:p><w:pPr><w:rPr>`
		cosmetic  = `<w:rFonts w:ascii="Example"/><w:sz w:val="20"/><w:color w:val="333333"/><w:i w:val="0"/><w:iCs w:val="false"/><w:u w:val="none"/>`
		paragraph = `</w:rPr><w:pPrChange w:id="2"><w:pPr><w:rPr><w:sz w:val="24"/></w:rPr></w:pPr></w:pPrChange></w:pPr><w:r><w:rPr>`
		preserved = `<w:i/><w:u w:val="single"/><w:vanish/><w:vertAlign w:val="superscript"/><w:rPrChange w:id="1"><w:rPr><w:rFonts w:ascii="Previous"/></w:rPr></w:rPrChange>`
		after     = `</w:rPr><w:t>Cells &amp; figures</w:t></w:r></w:p></w:tc></w:tr></w:tbl></w:body></w:document>`
	)
	parts := map[string][]byte{
		wordDocumentPart:               []byte(before + cosmetic + paragraph + cosmetic + preserved + after),
		"word/_rels/document.xml.rels": []byte("<Relationships/>"),
		"word/media/image1.png":        {0, 1, 2, 3},
	}
	compacted, ok := compactDOCXInlineFormatting(buildTestOOXMLArchive(t, parts))
	if !ok {
		t.Fatal("expected document inline properties to be compacted")
	}
	parts[wordDocumentPart] = []byte(before + paragraph + preserved + after)
	archive, err := zip.NewReader(bytes.NewReader(compacted), int64(len(compacted)))
	if err != nil || len(archive.File) != len(parts) {
		t.Fatalf("unexpected compacted ZIP: %v", err)
	}
	for _, part := range archive.File {
		reader, err := part.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || !bytes.Equal(content, parts[part.Name]) {
			t.Fatalf("part %q differs from expected bytes", part.Name)
		}
	}
}

func TestStripOOXMLMediaDropsEmbeddedMediaAndPreservesXML(t *testing.T) {
	docxBytes := buildTestOOXMLArchive(t, map[string][]byte{
		"[Content_Types].xml":   []byte(`<Types/>`),
		"word/document.xml":     []byte(`<w:document>安全检查指引</w:document>`),
		"word/media/image1.png": bytes.Repeat([]byte("X"), 64*1024),
	})
	stripped, ok := stripOOXMLMedia(docxBytes)
	if !ok {
		t.Fatal("expected stripOOXMLMedia to succeed when word/media/* is present")
	}
	if len(stripped) >= len(docxBytes) {
		t.Fatalf("expected stripped archive (%d) to be smaller than original (%d)", len(stripped), len(docxBytes))
	}
	zr, err := zip.NewReader(bytes.NewReader(stripped), int64(len(stripped)))
	if err != nil {
		t.Fatalf("open stripped zip: %v", err)
	}
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "word/media/") {
			t.Fatalf("media entry %q was not stripped", f.Name)
		}
	}

	// Oversized request (> MAX_FILE_SIZE_MB) skips primary gRPC call, strips media, and falls back cleanly.
	t.Setenv("MAX_FILE_SIZE_MB", "1")
	var storedBuf bytes.Buffer
	szw := zip.NewWriter(&storedBuf)
	for _, entry := range []struct {
		name string
		body []byte
	}{
		{"[Content_Types].xml", []byte(`<Types/>`)},
		{"word/document.xml", []byte(`<w:document>工业气体安全检查指引</w:document>`)},
		{"word/media/image1.bmp", bytes.Repeat([]byte{0xAB}, 2*1024*1024)},
	} {
		w, err := szw.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := szw.Close(); err != nil {
		t.Fatal(err)
	}
	bigDocx := storedBuf.Bytes()
	limitErr := fmt.Errorf("%w: resource limit exceeded (max_asset_total_bytes)", anydoc.ErrResourceLimit)
	fallback := &stubDocReader{result: &types.ReadResult{MarkdownContent: "工业气体安全检查指引"}}
	res, err := NewAnydocReader(nil, fallback).readResourceLimitFallback(
		context.Background(),
		&types.ReadRequest{
			FileName:    "工业气体生产经营企业现场安全检查指引.docx",
			FileType:    "docx",
			FileContent: bigDocx,
		},
		"docx",
		"docx",
		limitErr,
	)
	if err != nil {
		t.Fatalf("expected stripped fallback to succeed, got: %v", err)
	}
	if res.Metadata["anydoc_fallback"] != "resource_limit_text_only" {
		t.Fatalf("unexpected fallback metadata: %#v", res.Metadata)
	}
	if fallback.got != nil && len(fallback.got.FileContent) >= len(bigDocx) {
		t.Fatalf("fallback should have received media-stripped archive, got %d bytes", len(fallback.got.FileContent))
	}
}

func TestAnydocReaderResourceLimitPreservesErrWithoutFallback(t *testing.T) {
	limitErr := fmt.Errorf("%w: max_xml_nodes", anydoc.ErrResourceLimit)
	_, err := NewAnydocReader(nil, nil).readResourceLimitFallback(
		context.Background(),
		&types.ReadRequest{FileName: "xlsx50k.xlsx", FileType: "xlsx", FileContent: []byte("not-a-zip")},
		"xlsx",
		"xlsx",
		limitErr,
	)
	if !errors.Is(err, anydoc.ErrResourceLimit) {
		t.Fatalf("expected wrapped ErrResourceLimit, got %v", err)
	}
}
