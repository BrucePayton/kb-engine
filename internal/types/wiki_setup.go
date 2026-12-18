package types

// WikiFolderTreeNode is one directory in a preconfigured Wiki tree.
type WikiFolderTreeNode struct {
	Name     string               `json:"name" binding:"required"`
	Children []WikiFolderTreeNode `json:"children,omitempty"`
}

type WikiFolderImportRequest struct {
	Folders []WikiFolderTreeNode `json:"folders" binding:"required,min=1"`
}

type WikiFolderImportResult struct {
	CreatedCount int           `json:"created_count"`
	ReusedCount  int           `json:"reused_count"`
	Folders      []*WikiFolder `json:"folders"`
}

// WikiEnableRequest changes only Wiki configuration, preserving RAG settings.
// Both prompts must be supplied; an empty string explicitly clears a prompt.
type WikiEnableRequest struct {
	ContentInstructions    *string `json:"content_instructions" binding:"required"`
	ExtractionInstructions *string `json:"extraction_instructions" binding:"required"`
	SynthesisModelID       *string `json:"synthesis_model_id,omitempty"`
}

// WikiBuildResult describes the asynchronous rebuild request submitted for
// the existing documents in a knowledge base.
type WikiBuildResult struct {
	BuildID         string `json:"build_id,omitempty"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	DocumentCount   int    `json:"document_count"`
	QueuedCount     int    `json:"queued_count"`
	SkippedCount    int    `json:"skipped_count"`
	Status          string `json:"status"`
}
