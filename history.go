package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const historyTool = "lark_docs_history_list"

func documentHistoryTool(doc M) M {
	return M{
		"name":        historyTool,
		"description": "List a Docx document's edit history as the authorized user. See revisions, editors, and modification times. The user needs edit access to the document.",
		"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"doc"}, "properties": M{
			"doc":        doc,
			"page_size":  M{"type": "integer", "minimum": 1, "maximum": 20, "default": 20},
			"page_token": textField("Pagination token from the previous page of this document's history.", 1024),
		}},
		"outputSchema": M{"type": "object", "required": []string{"entries", "has_more"}, "properties": M{
			"entries": M{"type": "array", "items": M{"type": "object", "properties": M{
				"revision_id":        M{"type": "integer", "description": "Document revision number."},
				"history_version_id": M{"type": "string", "description": "ID of this entry in the document history."},
				"edit_time":          M{"type": "string", "format": "date-time", "description": "Modification time in RFC3339."},
				"editor_ids":         M{"type": "array", "items": M{"type": "string"}, "description": "Open IDs of the editors."},
				"type":               M{"type": "integer"},
				"name":               M{"type": "string"},
				"description":        M{"type": "string"},
			}}},
			"has_more":   M{"type": "boolean"},
			"page_token": M{"type": "string", "description": "Pass this value to fetch the next page when has_more is true."},
			"editor_names": M{"type": "object", "additionalProperties": M{"type": "string"},
				"description": "Names keyed by editor Open ID when visible to the authorized user."},
		}},
		"annotations": M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
	}
}

type historyArgs struct {
	Doc       string `json:"doc"`
	PageSize  *int   `json:"page_size"`
	PageToken string `json:"page_token"`
}

func (p historyArgs) commandLine() ([]string, error) {
	if !validDoc(p.Doc) {
		return nil, errors.New("doc must be a Docx token or HTTPS /docx/ or /wiki/ URL")
	}
	if len(p.PageToken) > 1024 || strings.ContainsAny(p.PageToken, "\x00\r\n") {
		return nil, errors.New("invalid page_token")
	}
	argv := []string{"docs", "+history-list", "--as=user", "--format=json", "--doc=" + p.Doc}
	if p.PageSize != nil {
		if *p.PageSize < 1 || *p.PageSize > 20 {
			return nil, errors.New("page_size must be between 1 and 20")
		}
		argv = appendFlag(argv, "page-size", strconv.Itoa(*p.PageSize))
	}
	return appendFlag(argv, "page-token", p.PageToken), nil
}

type historyEntry struct {
	RevisionID       json.Number `json:"revision_id,omitempty"`
	HistoryVersionID string      `json:"history_version_id,omitempty"`
	EditTime         string      `json:"edit_time,omitempty"`
	EditorIDs        []string    `json:"editor_ids,omitempty"`
	Type             *int        `json:"type,omitempty"`
	Name             string      `json:"name,omitempty"`
	Description      string      `json:"description,omitempty"`
}

func (a *adapter) historyResult(ctx context.Context, stdout []byte) M {
	var output struct {
		Data *struct {
			Entries   []historyEntry `json:"entries"`
			HasMore   bool           `json:"has_more"`
			PageToken string         `json:"page_token"`
		} `json:"data"`
	}
	if json.Unmarshal(stdout, &output) != nil || output.Data == nil {
		return toolResult("Lark CLI returned an invalid document history page.", true)
	}
	page := output.Data
	if page.Entries == nil {
		page.Entries = []historyEntry{}
	}
	result := M{"entries": page.Entries, "has_more": page.HasMore}
	if page.PageToken != "" {
		result["page_token"] = page.PageToken
	}
	if names := a.lookupHistoryEditorNames(ctx, page.Entries); len(names) > 0 {
		result["editor_names"] = names
	}
	return structuredToolResult(result, false)
}

func (a *adapter) lookupHistoryEditorNames(ctx context.Context, entries []historyEntry) map[string]string {
	const limit = 100 // +search-user accepts at most 100 Open IDs per call.
	var ids []string
	requested := make(map[string]bool)
	for _, entry := range entries {
		for _, id := range entry.EditorIDs {
			if len(ids) == limit {
				break
			}
			if !strings.HasPrefix(id, "ou_") || !documentToken.MatchString(id) || requested[id] {
				continue
			}
			requested[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// Preserve the history page if editor names are unavailable.
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	argv := []string{"contact", "+search-user", "--as=user", "--json", "--user-ids=" + strings.Join(ids, ",")}
	output := runCLI(lookupCtx, a.bin, argv, "", "", maxOutput)
	var result struct {
		OK   bool `json:"ok"`
		Data struct {
			Users []struct {
				ID            string `json:"open_id"`
				LocalizedName string `json:"localized_name"`
				Name          string `json:"name"`
			} `json:"users"`
		} `json:"data"`
	}
	if output.err != nil || output.stdout.overflow || json.Unmarshal(output.stdout.Bytes(), &result) != nil || !result.OK {
		return nil
	}
	names := make(map[string]string)
	for _, user := range result.Data.Users {
		name := user.LocalizedName
		if name == "" {
			name = user.Name
		}
		if requested[user.ID] && name != "" {
			names[user.ID] = name
		}
	}
	return names
}
