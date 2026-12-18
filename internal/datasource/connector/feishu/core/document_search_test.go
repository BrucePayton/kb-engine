package core

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestSearchAccessibleDriveFilesAllPagesUsesDelegatedIdentityAndPaginates(t *testing.T) {
	var calls int
	ts, cfg := retryTestServer(t, "/open-apis/search/v2/doc_wiki/search", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if got := r.Header.Get("Authorization"); got != "Bearer delegated-user-token" {
			t.Fatalf("Authorization = %q", got)
		}
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["query"] != "" || body["page_size"] != float64(20) {
			t.Fatalf("unexpected search body: %#v", body)
		}

		response := DriveDocumentSearchResponse{ApiResponse: ApiResponse{Code: 0}}
		switch body["page_token"] {
		case nil:
			response.Data.HasMore = true
			response.Data.PageToken = "page-2"
			response.Data.Results = []DriveDocumentSearchResult{{
				TitleHighlighted: "<h>共享</h>文档", EntityType: "DOCX",
				ResultMeta: DriveDocumentSearchMeta{DocTypes: "DOCX", Token: "doc-1", UpdateTime: 123},
			}}
		case "page-2":
			response.Data.Results = []DriveDocumentSearchResult{
				{TitleHighlighted: "数据表", EntityType: "SHEET", ResultMeta: DriveDocumentSearchMeta{Token: "sheet-1", UpdateTime: 456}},
				{TitleHighlighted: "不支持", EntityType: "MINDNOTE", ResultMeta: DriveDocumentSearchMeta{Token: "mind-1"}},
			}
		default:
			t.Fatalf("unexpected page token %#v", body["page_token"])
		}
		writeJSON(w, response)
	})
	defer ts.Close()
	cfg.AuthorizationMode = AuthorizationModeUserDelegated
	cfg.UserAccessToken = "delegated-user-token"

	files, err := NewClient(cfg).SearchAccessibleDriveFilesAllPages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if len(files) != 2 {
		t.Fatalf("files = %#v", files)
	}
	if files[0].Name != "共享文档" || files[0].Type != "docx" || files[0].ModifiedTime != "123" {
		t.Fatalf("first file = %#v", files[0])
	}
	if files[1].Token != "sheet-1" || files[1].Type != "sheet" {
		t.Fatalf("second file = %#v", files[1])
	}
}
