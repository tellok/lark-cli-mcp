package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCommandCatalogDiscovery(t *testing.T) {
	version, revision := "1.0.100", strings.Repeat("a", 40)
	schema := json.RawMessage(`{"name":"calendar events get","inputSchema":{},"outputSchema":{"type":"object"}}`)
	paths := "calendar events get\ndocs +history-list\n"
	pack := commandCatalog{
		Version: version, Revision: revision, PathsSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(paths))),
		Commands: []catalogCommand{
			{Path: "calendar events get", Source: "service", Runnable: true, Schema: schema},
			{Path: "docs +history-list", Source: "shortcut", Runnable: true, Short: "List document edit history",
				Flags: []M{{"name": "doc", "required": true}}},
		},
	}
	raw, err := json.Marshal(pack)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := parseCommandCatalog(strings.NewReader(string(raw)), version, revision)
	if err != nil {
		t.Fatal(err)
	}
	pack.Commands = pack.Commands[:1]
	incomplete, err := json.Marshal(pack)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCommandCatalog(strings.NewReader(string(incomplete)), version, revision); err == nil {
		t.Fatal("catalog with a missing command parsed successfully")
	}
	adapter := &adapter{commands: catalog}
	ctx := context.Background()
	call := func(args string) request {
		return request{Method: "tools/call", Params: json.RawMessage(`{"name":"lark_cli_catalog","arguments":` + args + `}`)}
	}
	discover := func(args string) M {
		t.Helper()
		result, code, message := adapter.respond(ctx, call(args))
		if code != 0 || result.(M)["isError"] != false {
			t.Fatalf("catalog call failed: %d %s %v", code, message, result)
		}
		return result.(M)["structuredContent"].(M)
	}
	if page := discover(`{"limit":1}`); page["total"] != 2 || page["next_cursor"] != 1 {
		t.Fatalf("unexpected pagination: %v", page)
	}
	if page := discover(`{"query":"document history"}`); page["total"] != 1 {
		t.Fatalf("shortcut not found: %v", page)
	}
	history := discover(`{"command":["docs","+history-list"]}`)["metadata"].(catalogCommand)
	if history.Flags[0]["required"] != true || len(history.Schema) != 0 {
		t.Fatalf("unexpected shortcut metadata: %v", history)
	}
	typed := discover(`{"command":["calendar","events","get"]}`)["metadata"].(catalogCommand)
	if string(typed.Schema) != string(schema) {
		t.Fatalf("official schema changed: %s", typed.Schema)
	}
	adapter.documentsOnly = true
	if _, code, _ := adapter.respond(ctx, call(`{}`)); code != -32602 {
		t.Fatalf("document-only profile allowed catalog access: %d", code)
	}
}
