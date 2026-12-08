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
