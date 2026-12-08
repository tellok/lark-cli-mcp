package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fakeCLI(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "lark-cli")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestNativeCLIUsesOfficialGroupsAndSchema(t *testing.T) {
	bin := fakeCLI(t, `
case "$1" in
__complete) printf '%s\n' 'schema' 'new-domain	New group' 'config	CLI configuration' ':4' ;;
schema) printf '%s\n' '[{"name":"mail user_mailbox.messages list","description":"Read mail"},{"name":"mail user_mailbox.messages get","description":"Get mail"}]' ;;
new-domain) printf '<%s>\n' "$@" ;;
*) exit 2 ;;
esac
`)
	groups, err := discoverCLI(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	a := &adapter{bin: bin, catalog: cliCatalog{domains: groups}}
	if len(groups) != 3 || groups[1].name != "new-domain" {
		t.Fatalf("discovered %+v", groups)
	}
	value, ok := a.callCLITool(context.Background(), cliDomainPrefix+"new-domain",
		json.RawMessage(`{"argv":["+exact","--name=a b; \"quoted\""]}`))
	want := "<new-domain>\n<+exact>\n<--name=a b; \"quoted\">\n"
	if !ok || value["isError"] != false || value["structuredContent"].(M)["stdout"] != want {
		t.Fatalf("native command result: %#v", value)
	}
	if _, ok := a.callCLITool(context.Background(), cliDomainPrefix+"unknown", nil); ok {
		t.Fatal("mapped an unknown domain")
	}
	list := a.listCLISchemas(context.Background(), json.RawMessage(`{"prefix":"mail.user_mailbox.messages","limit":1}`))
	result := list["structuredContent"].(M)
	methods := result["methods"].([]cliMethodSummary)
	if result["total"] != 2 || result["next_cursor"] != 1 || methods[0].Method != "mail.user_mailbox.messages.get" {
		t.Fatalf("unexpected schema page: %#v", result)
	}
}

func TestCommandDescriptionUsesSchemaAndPointsToSkill(t *testing.T) {
	upstreamDescription := "Read an event. Keep paging while `page_token` changes.\n\nParameters:\n" +
		"- `page_token`: Repeated cursor description.\n- **--page-size** (int): Repeated size description.\n" +
		"- data.items.operation：Repeated nested description.\n\n" + strings.Repeat("长描述", 240)
	upstreamSchema, err := json.Marshal(M{
		"name": "calendar events get", "description": upstreamDescription,
		"inputSchema": M{"type": "object", "properties": M{
			"params": M{"properties": M{"page_token": M{"type": "string"}, "page_size": M{"type": "integer", "flag": "--page-size"}}},
			"data":   M{"properties": M{"items": M{"items": M{"properties": M{"operation": M{"type": "string"}}}}}},
		}},
		"outputSchema": M{"type": "object", "properties": M{"event_id": M{"type": "string"}}},
		"_meta":        M{"scopes": []string{"calendar:calendar.event:read"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bin := fakeCLI(t, `
case "$1" in
schema)
    if [ "$#" = 1 ]; then
        cat <<'SCHEMA'
[`+string(upstreamSchema)+`]
SCHEMA
    else
        cat <<'SCHEMA'
`+string(upstreamSchema)+`
SCHEMA
    fi
    ;;
calendar)
    cat <<'HELP'
Read an event; --page-size count; newest first.
--page-size: Repeated help description.

Flags:
  --page-size int      Limit the result.
HELP
    ;;
*) exit 2 ;;
esac
`)
	a := &adapter{bin: bin, skills: &skillPack{index: map[string]skillEntry{
		skillRoot + "lark-calendar/SKILL.md": {},
	}}}
	ctx := context.Background()
	reply, _ := a.callCLITool(ctx, cliSchemaGetTool, json.RawMessage(`{"method":"calendar.events.get"}`))
	var displayed, original map[string]json.RawMessage
	if json.Unmarshal([]byte(reply["structuredContent"].(M)["stdout"].(string)), &displayed) != nil ||
		json.Unmarshal(upstreamSchema, &original) != nil {
		t.Fatal("invalid schema JSON")
	}
	for _, key := range []string{"name", "inputSchema", "outputSchema", "_meta"} {
		if string(displayed[key]) != string(original[key]) {
			t.Fatalf("schema field %s changed", key)
		}
	}
	var description string
	if err := json.Unmarshal(displayed["description"], &description); err != nil {
		t.Fatal(err)
	}
	guideHint := `first call lark_get_skill_guide with skill="lark-calendar"`
	if !utf8.ValidString(description) || utf8.RuneCountInString(description) > maxDescriptionRunes ||
		!strings.Contains(description, guideHint) || !strings.Contains(description, "Keep paging while `page_token` changes.") ||
		!strings.Contains(description, "…") || strings.Contains(description, "Repeated") || strings.Contains(description, "Parameters:") {
		t.Fatalf("bad displayed description: %q", description)
	}
	list := a.listCLISchemas(ctx, nil)["structuredContent"].(M)["methods"].([]cliMethodSummary)
	if len(list) != 1 || list[0].Description != description {
		t.Fatalf("schema listing disagrees with detail: %+v", list)
	}
	raw, _ := a.callCLITool(ctx, cliSchemaGetTool, json.RawMessage(`{"method":"calendar.events.get","raw":true}`))
	if stdout := raw["structuredContent"].(M)["stdout"]; stdout != string(upstreamSchema)+"\n" {
		t.Fatal("raw schema differs from the official CLI output")
	}
	help, _ := a.callCLITool(ctx, cliHelpTool, json.RawMessage(`{"command":["calendar","events","get"]}`))
	helper := help["structuredContent"].(M)
	if desc := helper["description"].(string); !strings.Contains(desc, guideHint) ||
		!strings.Contains(desc, "Read an event; newest first.") || strings.Contains(desc, "Repeated") || strings.Contains(desc, "--page-size") ||
		!strings.Contains(helper["stdout"].(string), "Repeated help description.") {
		t.Fatalf("bad help result: %+v", helper)
	}
}

func TestNativeCLITransfersFilesAndStdin(t *testing.T) {
	bin := fakeCLI(t, `
test "$1" = api
test "$(cat)" = 'stdin content'
cat inputs/file.bin > result.bin
printf '\377'
`)
	a := &adapter{bin: bin}
	value := a.callNativeCLI(context.Background(), "", json.RawMessage(
		`{"argv":["api","POST","/example"],"stdin":"stdin content","files":{"inputs/file.bin":"AAEC"},"read_files":["result.bin"]}`))
	if value["isError"] != false {
		t.Fatalf("native file transfer failed: %#v", value)
	}
	result := value["structuredContent"].(M)
	if result["exit_code"] != 0 || !slices.Equal(result["stdout_base64"].([]byte), []byte{255}) ||
		base64.StdEncoding.EncodeToString(result["files"].(map[string][]byte)["result.bin"]) != "AAEC" {
		t.Fatalf("unexpected native tool result: %#v", result)
	}
	bad := a.callNativeCLI(context.Background(), "", json.RawMessage(`{"argv":["api"],"files":{"../escape":"AA=="}}`))
	if bad["isError"] != true {
		t.Fatal("accepted a path outside the temporary workspace")
	}
}

func TestBackgroundCLIStreamsAndCancels(t *testing.T) {
	bin := fakeCLI(t, `
echo first
echo diagnostic >&2
sleep 30
`)
	jobs := newCLIJobs(context.Background())
	defer jobs.close()
	a := &adapter{bin: bin, jobs: jobs}
	start := a.callNativeCLI(context.Background(), "", json.RawMessage(`{"argv":["event","consume","example"],"background":true}`))
	id := start["structuredContent"].(M)["job_id"].(string)
	job := jobs.lookup(id)
	deadline := time.Now().Add(5 * time.Second)
	var outCursor, errCursor int64
	var stdout, stderr strings.Builder
	for stdout.Len() == 0 || stderr.Len() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("background output was not available")
		}
		poll := job.poll(id, outCursor, errCursor)["structuredContent"].(M)
		outCursor, errCursor = poll["stdout_cursor"].(int64), poll["stderr_cursor"].(int64)
		stdout.WriteString(poll["stdout"].(string))
		stderr.WriteString(poll["stderr"].(string))
		time.Sleep(5 * time.Millisecond)
	}
	if stdout.String() != "first\n" || stderr.String() != "diagnostic\n" {
		t.Fatalf("background streams: stdout %q stderr %q", stdout.String(), stderr.String())
	}
	job.cancel()
	jobs.wg.Wait()
	poll := job.poll(id, outCursor, errCursor)["structuredContent"].(M)
	if poll["state"] != "finished" || poll["canceled"] != true || poll["stdout"] != "" || poll["stderr"] != "" {
		t.Fatalf("canceled background command: %#v", poll)
	}
}
