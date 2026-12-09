package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestHistoryCommandLine(t *testing.T) {
	size := 20
	params := historyArgs{Doc: "https://example.feishu.cn/wiki/GoodToken", PageSize: &size, PageToken: "opaque/page=="}
	got, err := params.commandLine()
	want := []string{"docs", "+history-list", "--as=user", "--format=json", "--doc=" + params.Doc,
		"--page-size=20", "--page-token=opaque/page=="}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("history command = %q, %v", got, err)
	}
	tooSmall, tooLarge := 0, 21
	for _, invalid := range []historyArgs{
		{Doc: "@file"},
		{Doc: "DocToken", PageToken: "line\nbreak"},
		{Doc: "DocToken", PageSize: &tooSmall},
		{Doc: "DocToken", PageSize: &tooLarge},
	} {
		if _, err := invalid.commandLine(); err == nil {
			t.Errorf("accepted invalid history arguments: %#v", invalid)
		}
	}
}

func TestDocumentHistoryToolResult(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark-cli")
	const denied = `{"ok":false,"identity":"user","error":{"type":"api","code":3380004,"message":"PERMISSION DENIED","callid":"history-log"}}`
	script := `#!/bin/sh
test "$3" = --as=user || exit 2
case "$1:$2" in
docs:+history-list)
    case "$5" in
    --doc=AllowedDoc)
        printf '%s\n' '{"ok":true,"data":{"entries":[{"revision_id":142,"history_version_id":"9991234567890123456","edit_time":"2026-12-08T11:20:00Z","editor_ids":["ou_visible","ou_hidden","ou_visible"]}],"has_more":true,"page_token":"opaque/page=="}}'
        ;;
    --doc=EmptyDoc)
        printf '%s\n' '{"ok":true,"data":{"has_more":false}}'
        ;;
    --doc=DeniedDoc)
        printf '%s\n' '` + denied + `' >&2
        exit 4
        ;;
    esac
    ;;
contact:+search-user)
    test "$5" = --user-ids=ou_visible,ou_hidden || exit 2
    printf '%s\n' '{"ok":true,"data":{"users":[{"open_id":"ou_visible","localized_name":"An Editor","email":"editor@example.invalid"},{"open_id":"ou_unrelated","localized_name":"Unrelated"}]}}'
    ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &adapter{bin: bin, documentsOnly: true}
	call := func(doc string) M {
		params, err := json.Marshal(M{"name": historyTool, "arguments": M{"doc": doc}})
		if err != nil {
			t.Fatal(err)
		}
		return a.reply(context.Background(), request{Method: "tools/call", Params: params})["result"].(M)
	}
	result := call("AllowedDoc")
	if result["isError"] != false {
		t.Fatalf("history wasn't returned: %#v", result)
	}
	data := result["structuredContent"].(M)
	entry := data["entries"].([]historyEntry)[0]
	if entry.RevisionID != "142" || entry.HistoryVersionID != "9991234567890123456" ||
		entry.EditTime != "2026-12-08T11:20:00Z" || !slices.Equal(entry.EditorIDs, []string{"ou_visible", "ou_hidden", "ou_visible"}) {
		t.Fatalf("history entry = %#v", entry)
	}
	names := data["editor_names"].(map[string]string)
	if len(names) != 1 || names["ou_visible"] != "An Editor" ||
		data["has_more"] != true || data["page_token"] != "opaque/page==" {
		t.Fatalf("history page = %#v", data)
	}
	content := result["content"].([]M)[0]["text"].(string)
	expected, err := json.Marshal(data)
	if err != nil || content != string(expected) {
		t.Fatalf("text and structured history differ: %s, %v", content, err)
	}

	empty := call("EmptyDoc")
	page := empty["structuredContent"].(M)
	if entries := page["entries"].([]historyEntry); entries == nil || len(entries) != 0 || page["has_more"] != false {
		t.Fatalf("empty history page = %#v", page)
	}

	failure := call("DeniedDoc")
	if failure["isError"] != true || failure["content"].([]M)[0]["text"] != denied || failure["structuredContent"] != nil {
		t.Fatalf("history permission error = %#v", failure)
	}
}
