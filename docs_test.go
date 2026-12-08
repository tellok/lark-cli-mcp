package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDocumentCommandLines(t *testing.T) {
	doc := "https://example.feishu.cn/wiki/WikiDocTokenTest?from=wiki"
	newDoc := createArgs{Title: "Project & plan", Content: "@file\r\n<source>&", ParentToken: "FolderToken", DryRun: true}
	createArgv, createInput, err := newDoc.commandLine()
	createWant := []string{"docs", "+create", "--as=user", "--doc-format=xml", "--title=Project & plan",
		"--parent-token=FolderToken", "--dry-run", "--content=-"}
	if err != nil || !slices.Equal(createArgv, createWant) || createInput != "<p>@file</p><p>&lt;source&gt;&amp;</p>" {
		t.Fatalf("create = %v, %q, %v", createArgv, createInput, err)
	}
	if _, _, err := (createArgs{Title: "Project", ParentToken: "@file"}).commandLine(); err == nil {
		t.Fatal("expected a parent-token validation error")
	}
	size := 20
	searchArgv, err := (searchArgs{Query: "项目", PageSize: &size, PageToken: "opaque/token==", DryRun: true}).commandLine()
	searchWant := []string{"drive", "+search", "--as=user", "--format=json", "--doc-types=docx", "--query=项目",
		"--page-token=opaque/token==", "--page-size=20", "--dry-run"}
	if err != nil || !slices.Equal(searchArgv, searchWant) {
		t.Fatalf("search = %v, %v", searchArgv, err)
	}
	if _, err := (searchArgs{Query: strings.Repeat("文", 31)}).commandLine(); err == nil {
		t.Fatal("expected a query validation error")
	}

	argv, err := (fetchArgs{Doc: doc, Scope: "outline", Detail: "with-ids"}).commandLine()
	want := []string{"docs", "+fetch", "--as=user", "--doc=" + doc, "--scope=outline", "--detail=with-ids"}
	if err != nil || !slices.Equal(argv, want) {
		t.Fatalf("fetch command = %v, %v", argv, err)
	}

	content := "@file\n<source>&"
	revision := int64(7)
	edit := updateArgs{Doc: doc, Command: "block_replace", BlockID: "block-id", Content: &content, Revision: &revision}
	argv, stdin, err := edit.commandLine()
	want = []string{"docs", "+update", "--as=user", "--doc=" + doc, "--command=block_replace",
		"--content=-", "--block-id=block-id", "--doc-format=xml", "--revision-id=7"}
	if err != nil || !slices.Equal(argv, want) || stdin != "<p>@file</p><p>&lt;source&gt;&amp;</p>" {
		t.Fatalf("update = %v, %q, %v", argv, stdin, err)
	}

	edit.Command = "overwrite"
	if _, _, err := edit.commandLine(); err == nil {
		t.Fatal("unexpected unrestricted overwrite")
	}
	for _, badDoc := range []string{"file:///etc/passwd", "--as=bot", "https://example.feishu.cn/wiki/../../docx"} {
		if validDoc(badDoc) {
			t.Errorf("accepted invalid document reference %q", badDoc)
		}
	}
}

func TestCallDocumentReportsPartialUpdate(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark-cli")
	code := `#!/bin/sh
test "$1" = docs && test "$2" = +update && test "$3" = --as=user || exit 2
test "$(cat)" = '<p>new paragraph</p>' || exit 2
printf '%s\n' '{"ok":true,"data":{"result":"partial_success","warnings":["warning retained"]}}'
`
	if err := os.WriteFile(bin, []byte(code), 0700); err != nil {
		t.Fatal(err)
	}
	a := &adapter{bin: bin}
	args := json.RawMessage(`{"doc":"TestDoc","command":"append","content":"new paragraph"}`)
	result := a.callDocument(context.Background(), updateTool, args)
	if content := result["content"].([]M)[0]["text"].(string); result["isError"] != true || !strings.Contains(content, "warning retained") {
		t.Fatalf("partial update = %#v", result)
	}
}

func TestCallDocumentReturnsCLIErrorEnvelope(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lark-cli")
	const failure = `{"ok":false,"error":{"type":"config","subtype":"not_configured"}}`
	code := "#!/bin/sh\nprintf '%s\\n' '" + failure + "' >&2\nexit 3\n"
	if err := os.WriteFile(bin, []byte(code), 0700); err != nil {
		t.Fatal(err)
	}
	a := &adapter{bin: bin}
	result := a.callDocument(context.Background(), fetchTool, json.RawMessage(`{"doc":"TestDoc"}`))
	if result["isError"] != true || result["content"].([]M)[0]["text"] != failure {
		t.Fatalf("unconfigured CLI result = %#v", result)
	}
}
