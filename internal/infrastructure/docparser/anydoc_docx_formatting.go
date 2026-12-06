package docparser

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
)

const (
	wordDocumentPart = "word/document.xml"
	wordNamespace    = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	wordStrictNS     = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	maxDOCXXMLBytes  = 128 << 20
)

// compactDOCXInlineFormatting rewrites only the main document XML. All other
// package entries, including image bytes and relationship data, are copied
// unchanged. Anydoc enforces its own limits on the resulting package.
func compactDOCXInlineFormatting(data []byte) ([]byte, bool) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) > maxStrippedOOXMLEntries {
		return nil, false
	}

	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	compacted := false
	for _, part := range archive.File {
		if part.Name != wordDocumentPart {
			if err := writer.Copy(part); err != nil {
				return nil, false
			}
			continue
		}
		if compacted || part.UncompressedSize64 > maxDOCXXMLBytes {
			return nil, false
		}
		reader, err := part.Open()
		if err != nil {
			return nil, false
		}
		document, err := io.ReadAll(io.LimitReader(reader, maxDOCXXMLBytes+1))
		_ = reader.Close()
		if err != nil || len(document) > maxDOCXXMLBytes {
			return nil, false
		}
		document, compacted = stripDOCXInlineFormatting(document)
		if !compacted {
			return nil, false
		}
		header := part.FileHeader
		header.Method = zip.Deflate
		entry, err := writer.CreateHeader(&header)
		if err != nil {
			return nil, false
		}
		if _, err := entry.Write(document); err != nil {
			return nil, false
		}
	}
	if err := writer.Close(); err != nil || !compacted {
		return nil, false
	}
	return output.Bytes(), true
}

// Strip visual formatting from runs and paragraph marks. Use raw spans so
// namespaces, entities, text, structure and unselected properties keep their
// original byte representation.
func stripDOCXInlineFormatting(document []byte) ([]byte, bool) {
	decoder := xml.NewDecoder(bytes.NewReader(document))
	var output bytes.Buffer
	var ancestors []xml.Name
	var copiedThrough int64
	for {
		offset := decoder.InputOffset()
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
		switch element := token.(type) {
		case xml.StartElement:
			if isDOCXInlineProperties(ancestors, element.Name.Space) &&
				isCosmeticDOCXRunProperty(element) {
				if err := decoder.Skip(); err != nil {
					return nil, false
				}
				output.Write(document[copiedThrough:offset])
				copiedThrough = decoder.InputOffset()
				continue
			}
			ancestors = append(ancestors, element.Name)
		case xml.EndElement:
			ancestors = ancestors[:len(ancestors)-1]
		}
	}
	if copiedThrough == 0 {
		return nil, false
	}
	output.Write(document[copiedThrough:])
	return output.Bytes(), true
}

func isDOCXInlineProperties(ancestors []xml.Name, namespace string) bool {
	depth := len(ancestors)
	if depth < 2 || ancestors[depth-1] != (xml.Name{Space: namespace, Local: "rPr"}) {
		return false
	}
	parent := ancestors[depth-2]
	if parent == (xml.Name{Space: namespace, Local: "r"}) {
		return true
	}
	// The direct paragraph mark has run properties, too. Keep historical
	// properties inside pPrChange/other revision snapshots untouched.
	return depth >= 3 &&
		parent == (xml.Name{Space: namespace, Local: "pPr"}) &&
		ancestors[depth-3] == (xml.Name{Space: namespace, Local: "p"})
}

func isCosmeticDOCXRunProperty(element xml.StartElement) bool {
	namespace := element.Name.Space
	if namespace != wordNamespace && namespace != wordStrictNS {
		return false
	}
	switch element.Name.Local {
	case "rFonts", "sz", "szCs", "color", "kern":
		return true
	case "i", "iCs", "u":
		// Preserve active emphasis. The problematic exports emit explicit
		// inactive italic and underline properties on nearly every run.
		for _, attr := range element.Attr {
			if attr.Name.Space == namespace && attr.Name.Local == "val" {
				if element.Name.Local == "u" {
					return attr.Value == "none"
				}
				return attr.Value == "0" || attr.Value == "false" || attr.Value == "off"
			}
		}
	}
	return false
}
