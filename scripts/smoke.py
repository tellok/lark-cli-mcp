#!/usr/bin/env python3
"""Verify the actual release image on its native runner without live credentials."""

import base64
import hashlib
import json
import re
import secrets
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

EXTENSION = "io.modelcontextprotocol/skills"
GUIDE_TOOL = "lark_get_skill_guide"
CATALOG_TOOL = "lark_cli_catalog"
DOC_SKILL = "skill://lark-cli-mcp/lark-doc/SKILL.md"
DOC_REFERENCE = "skill://lark-cli-mcp/lark-doc/references/lark-doc-fetch.md"
FAKE_DOC = "https://example.feishu.cn/wiki/WikiDocTokenTest"
DOC_TOOLS = {
    "lark_docs_create", "lark_docs_search", "lark_docs_fetch", "lark_docs_update", "lark_docs_delete",
    "lark_docs_history_list",
}


def docker(*args, input=None):
    return subprocess.run(["docker", *args], input=input, check=True, text=True, capture_output=True, timeout=60).stdout


def rpc(request_id, method, params=None):
    return {"jsonrpc": "2.0", "id": request_id, "method": method, "params": params or {}}


def catalog_request(request_id, **arguments):
    return rpc(request_id, "tools/call", {"name": CATALOG_TOOL, "arguments": arguments})


def query(url, message, expected, token="", origin=""):
    headers = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
    if token:
        headers["Authorization"] = "Bearer " + token
    if origin:
        headers["Origin"] = origin
    request = Request(url, data=json.dumps(message).encode(), headers=headers)
    try:
        with urlopen(request, timeout=4) as response:
            assert response.status == expected, response.status
            return json.load(response) if expected == 200 else None
    except HTTPError as error:
        assert error.code == expected, error.code


def verify_catalog_pages(url, token, expected):
    paths = []
    cursor = 0
    while True:
        response = query(url, catalog_request(40, cursor=cursor, limit=100), 200, token)["result"]
        assert not response["isError"], response
        page = response["structuredContent"]
        assert page["version"] == expected["version"] and page["revision"] == expected["revision"]
        assert page["total"] == len(expected["commands"])
        paths.extend(" ".join(item["command"]) for item in page["commands"])
        if "next_cursor" not in page:
            break
        assert page["next_cursor"] == len(paths) and page["next_cursor"] > cursor
        cursor = page["next_cursor"]
    assert paths == [entry["path"] for entry in expected["commands"]], (
        f"Missing MCP paths: {sorted(set(entry['path'] for entry in expected['commands']) - set(paths))}, "
        f"unexpected: {sorted(set(paths) - {entry['path'] for entry in expected['commands']})}"
    )
    assert hashlib.sha256("".join(path + "\n" for path in paths).encode()).hexdigest() == expected["paths_sha256"]


def main(image, version):
    native_cli = ("run", "--rm", "--network", "none", "--entrypoint", "/usr/local/bin/lark-cli", image)
    cli_version = docker(*native_cli, "--version")
    assert cli_version.strip() == f"lark-cli version {version}", cli_version
    command_groups = {
        line.partition("\t")[0]
        for line in docker(*native_cli, "__complete", "").splitlines()
        if re.fullmatch(r"[a-z][a-z0-9-]*", line.partition("\t")[0])
    }
    assert {"calendar", "im", "sheets", "base", "api", "apps", "event", "auth", "config", "wiki"} <= command_groups
    packed_catalog = json.loads(docker("run", "--rm", "--network", "none", "--entrypoint", "cat", image,
                                       "/usr/local/share/lark-command-catalog.json"))
    catalog_search = catalog_request(33, query="document history")
    notification = {"jsonrpc": "2.0", "method": "notifications/initialized"}
    requests = [
        rpc(1, "initialize", {"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "smoke", "version": "1"}}),
        notification,
        rpc(2, "tools/list"),
        rpc(3, "skills/list"),
        rpc(4, "skills/get", {"uri": DOC_SKILL}),
        rpc(5, "resources/read", {"uri": DOC_SKILL}),
        rpc(6, "resources/read", {"uri": DOC_REFERENCE}),
        rpc(7, "tools/call", {"name": GUIDE_TOOL}),
        rpc(8, "tools/call", {"name": GUIDE_TOOL, "arguments": {"skill": "lark-doc"}}),
        rpc(9, "tools/call", {"name": GUIDE_TOOL, "arguments": {"skill": "lark-doc", "file": "references/lark-doc-fetch.md"}}),
        rpc(10, "tools/call", {"name": GUIDE_TOOL, "arguments": {"skill": "lark-doc", "file": "../lark-shared/SKILL.md"}}),
        rpc(11, "resources/read", {"uri": "file:///etc/passwd"}),
        rpc(12, "tools/call", {"name": "lark_docs_fetch", "arguments": {"doc": FAKE_DOC, "scope": "outline"}}),
        rpc(13, "tools/call", {"name": "lark_docs_update", "arguments": {"doc": FAKE_DOC, "command": "overwrite", "content": "x"}}),
        rpc(15, "tools/call", {"name": "lark_cli_help", "arguments": {"command": ["im", "+messages-send"]}}),
        rpc(16, "tools/call", {"name": "lark_cli_schema_list", "arguments": {"prefix": "mail.user_mailbox.messages", "limit": 2}}),
        rpc(17, "tools/call", {"name": "lark_cli_schema_get", "arguments": {"method": "calendar.events.get"}}),
        rpc(18, "tools/call", {"name": "lark_cmd_auth", "arguments": {
            "argv": ["qrcode", "https://example.com/device?code=fixture", "--output", "result.png"],
            "read_files": ["result.png"],
        }}),
        rpc(24, "tools/call", {"name": "lark_cli_schema_get", "arguments": {"method": "calendar.events.get", "raw": True}}),
        rpc(25, "tools/call", {"name": "lark_cli_help", "arguments": {"command": ["im", "+chat-create"]}}),
        rpc(32, "tools/call", {"name": "lark_docs_history_list", "arguments": {"doc": FAKE_DOC}}),
        catalog_search,
        catalog_request(34, command=["docs", "+history-list"]),
        catalog_request(35, command=["calendar", "events", "get"]),
    ]
    payload = "".join(json.dumps(item) + "\n" for item in requests)
    results = [json.loads(line) for line in docker("run", "--rm", "--network", "none", "-i", image, input=payload).splitlines()]
    assert [item["id"] for item in results] == [item["id"] for item in requests if "id" in item]
    responses = {item["id"]: item for item in results}
    info = responses[1]["result"]
    assert info["serverInfo"] == {"name": "lark-cli-mcp", "version": version}
    assert info["capabilities"]["extensions"][EXTENSION] == {}
    tools = {tool["name"]: tool for tool in responses[2]["result"]["tools"]}
    assert set(tools) == DOC_TOOLS | {GUIDE_TOOL, "lark_cli_help",
                          "lark_cli_schema_list", "lark_cli_schema_get", "lark_cli_call",
                          "lark_cli_job_poll", "lark_cli_job_cancel", CATALOG_TOOL} | {"lark_cmd_" + name for name in command_groups}
    assert tools[CATALOG_TOOL]["annotations"]["readOnlyHint"]
    assert CATALOG_TOOL in info["instructions"]
    assert tools[GUIDE_TOOL]["annotations"]["readOnlyHint"]
    assert tools[GUIDE_TOOL]["description"].startswith("CALL THIS FIRST")
    for name, tool in tools.items():
        assert len(tool["description"]) <= 512
        if name != GUIDE_TOOL:
            assert f"first call {GUIDE_TOOL}" in tool["description"]
    assert tools["lark_docs_update"]["annotations"]["destructiveHint"]
    history_tool = tools["lark_docs_history_list"]
    assert history_tool["annotations"]["readOnlyHint"] and not history_tool["annotations"]["destructiveHint"]
    history_fields = history_tool["outputSchema"]["properties"]["entries"]["items"]["properties"]
    assert {"revision_id", "editor_ids", "edit_time"} <= set(history_fields)
    assert responses[32]["result"]["isError"]
    assert json.loads(responses[32]["result"]["content"][0]["text"])["error"]["subtype"] == "not_configured"
    for name in DOC_TOOLS:
        assert GUIDE_TOOL in tools[name]["description"] and DOC_SKILL in tools[name]["description"]

    listed = responses[3]["result"]
    assert listed["resultType"] == "complete"
    entries = {entry["uri"]: entry for entry in listed["skills"]}
    assert "skill://lark-cli-mcp/lark-shared/SKILL.md" in entries
    assert responses[4]["result"] == {"skill": entries[DOC_SKILL], "resultType": "complete"}
    assert "lark-doc" in responses[7]["result"]["content"][0]["text"]
    manifest = {file["uri"]: file for file in entries[DOC_SKILL]["resources"]}
    for uri, resource_id, tool_id in ((DOC_SKILL, 5, 8), (DOC_REFERENCE, 6, 9)):
        raw = responses[resource_id]["result"]["contents"][0]["text"]
        assert responses[tool_id]["result"]["content"][0]["text"] == raw
        payload_bytes = raw.encode()
        assert manifest[uri]["size"] == len(payload_bytes)
        assert manifest[uri]["digest"] == "sha256:" + hashlib.sha256(payload_bytes).hexdigest()
    assert responses[10]["result"]["isError"]
    assert responses[11]["error"]["code"] == -32602
    assert responses[12]["result"]["isError"]
    assert json.loads(responses[12]["result"]["content"][0]["text"])["error"]["subtype"] == "not_configured"
    assert responses[13]["result"]["isError"]
    shortcut_help = responses[15]["result"]["structuredContent"]
    assert "--chat-id" in shortcut_help["stdout"]
    assert f'first call {GUIDE_TOOL} with skill="lark-im"' in shortcut_help["description"]
    chat_create_help = responses[25]["result"]["structuredContent"]
    assert "--chat-mode" in chat_create_help["stdout"] and "--chat-mode" not in chat_create_help["description"]
    listed_methods = responses[16]["result"]["structuredContent"]
    assert listed_methods["total"] > 2 and listed_methods["next_cursor"] == 2
    assert all(m["method"].startswith("mail.user_mailbox.messages") for m in listed_methods["methods"])
    assert all(f'first call {GUIDE_TOOL} with skill="lark-mail"' in m["description"] for m in listed_methods["methods"])
    schema = json.loads(responses[17]["result"]["structuredContent"]["stdout"])
    raw_schema = json.loads(responses[24]["result"]["structuredContent"]["stdout"])
    search, history, typed = (responses[i]["result"] for i in (33, 34, 35))
    assert not any(response["isError"] for response in (search, history, typed))
    assert ["docs", "+history-list"] in [entry["command"] for entry in search["structuredContent"]["commands"]]
    history = history["structuredContent"]
    assert f'first call {GUIDE_TOOL} with skill="lark-doc"' in history["description"]
    assert history["metadata"]["risk"] == "read" and history["metadata"]["source"] == "shortcut"
    assert "schema" not in history["metadata"]
    history_flags = {flag["name"]: flag for flag in history["metadata"]["flags"]}
    assert history_flags["doc"]["required"] and history_flags["page-size"]["default"] == "20"
    assert typed["structuredContent"]["metadata"]["schema"] == raw_schema
    assert schema["name"] == "calendar events get"
    assert f'first call {GUIDE_TOOL} with skill="lark-calendar"' in schema["description"]
    assert GUIDE_TOOL not in raw_schema["description"]
    assert {k: v for k, v in schema.items() if k != "description"} == {
        k: v for k, v in raw_schema.items() if k != "description"
    }
    returned_file = responses[18]["result"]["structuredContent"]["files"]["result.png"]
    assert base64.b64decode(returned_file).startswith(b"\x89PNG\r\n\x1a\n")

    dry_run = rpc(14, "tools/call", {"name": "lark_docs_update", "arguments": {
        "doc": FAKE_DOC, "command": "append", "content": "A & B\nSecond line <example>",
        "revision_id": 12, "dry_run": True,
    }})
    typed = rpc(19, "tools/call", {"name": "lark_cmd_calendar", "arguments": {
        "argv": ["events", "get", "--calendar-id", "primary", "--event-id", "event_id", "--dry-run"],
    }})
    raw = rpc(20, "tools/call", {"name": "lark_cli_call", "arguments": {
        "argv": ["api", "GET", "/open-apis/calendar/v4/calendars", "--dry-run"],
    }})
    previews = docker("run", "--rm", "--network", "none", "-i",
                  "-e", "LARKSUITE_CLI_APP_ID=dry-run",
                  "-e", "LARKSUITE_CLI_APP_SECRET=dry-run-secret",
                  "-e", "LARKSUITE_CLI_USER_ACCESS_TOKEN=dry-run-user-token", image,
                  input="".join(json.dumps(message) + "\n" for message in (dry_run, typed, raw)))
    command_results = [json.loads(line)["result"] for line in previews.splitlines()]
    preview = command_results[0]
    assert not preview["isError"], preview
    output = json.loads(preview["content"][0]["text"])
    assert output["ok"] and output["dry_run"] and output["identity"] == "user"
    body = output["data"]["api"][0]["body"]
    assert body["revision_id"] == 12
    assert body["content"] == "<p>A &amp; B</p><p>Second line &lt;example&gt;</p>"
    for command, suffix in zip(command_results[1:], ("/primary/events/event_id", "/calendars"), strict=True):
        assert not command["isError"], command
        tool_result = command["structuredContent"]
        assert tool_result["exit_code"] == 0
        envelope = json.loads(tool_result["stdout"])
        assert envelope["dry_run"] and envelope["data"]["api"][0]["url"].endswith(suffix)

    doc_requests = [
        requests[0], requests[2], requests[3], raw, catalog_search,
        rpc(26, "tools/call", {"name": GUIDE_TOOL, "arguments": {"skill": "lark-doc"}}),
        rpc(27, "tools/call", {"name": "lark_cmd_docs", "arguments": {"argv": ["+create", "--help"]}}),
        rpc(28, "tools/call", {"name": "lark_docs_create", "arguments": {
            "title": "Plan & Q1", "content": "Text <example>", "parent_token": "FolderToken", "dry_run": True,
        }}),
        rpc(29, "tools/call", {"name": "lark_docs_search", "arguments": {
            "query": "项目", "page_size": 5, "dry_run": True,
        }}),
        rpc(30, "tools/call", {"name": "lark_docs_delete", "arguments": {"doc": FAKE_DOC, "dry_run": True}}),
        rpc(31, "tools/call", {"name": "lark_docs_delete", "arguments": {"doc": FAKE_DOC}}),
    ]
    doc_responses = docker(
        "run", "--rm", "--network", "none", "-i", "-e", "LARK_MCP_DOCS_ONLY=1",
        "-e", "LARKSUITE_CLI_APP_ID=dry-run", "-e", "LARKSUITE_CLI_APP_SECRET=dry-run-secret",
        "-e", "LARKSUITE_CLI_USER_ACCESS_TOKEN=dry-run-user-token", image,
        input="".join(json.dumps(item) + "\n" for item in doc_requests),
    )
    by_id = {item["id"]: item for item in map(json.loads, doc_responses.splitlines())}
    assert "extensions" not in by_id[1]["result"]["capabilities"]
    assert {tool["name"] for tool in by_id[2]["result"]["tools"]} == DOC_TOOLS
    assert by_id[3]["error"]["code"] == -32601
    for blocked in (20, 26, 27, 33):
        assert by_id[blocked]["error"]["code"] == -32602
    create = json.loads(by_id[28]["result"]["content"][0]["text"])
    assert create["ok"] and create["dry_run"] and create["identity"] == "user"
    create_body = create["data"]["api"][0]["body"]
    assert create_body["parent_token"] == "FolderToken"
    assert create_body["content"] == "<title>Plan &amp; Q1</title>\n<p>Text &lt;example&gt;</p>"
    search = json.loads(by_id[29]["result"]["content"][0]["text"])
    assert search["ok"] and search["dry_run"] and search["identity"] == "user"
    search_body = search["data"]["api"][0]["body"]
    assert search_body["query"] == "项目" and search_body["page_size"] == 5
    assert search_body["doc_filter"] == search_body["wiki_filter"] == {}
    delete = json.loads(by_id[30]["result"]["content"][0]["text"])
    assert delete["ok"] and delete["dry_run"] and delete["identity"] == "user"
    delete_body = delete["data"]["api"][1]["body"]
    assert delete_body == {"obj_type": "docx", "include_children": False}
    assert by_id[31]["result"]["isError"]

    history_preview = docker(
        "run", "--rm", "--network", "none", "--entrypoint", "/usr/local/bin/lark-cli",
        "-e", "LARKSUITE_CLI_APP_ID=dry-run", "-e", "LARKSUITE_CLI_APP_SECRET=dry-run-secret",
        "-e", "LARKSUITE_CLI_USER_ACCESS_TOKEN=dry-run-user-token", image,
        "docs", "+history-list", "--as=user", "--format=json", "--doc=" + FAKE_DOC,
        "--page-size=5", "--page-token=opaque/page==", "--dry-run",
    )
    preview_history = json.loads(history_preview)
    assert preview_history["ok"] and preview_history["dry_run"] and preview_history["identity"] == "user"
    history_call = preview_history["data"]["api"][0]
    assert history_call["method"] == "GET" and history_call["url"].endswith("/histories")
    assert history_call.get("params", history_call.get("query")) == {"page_size": 5, "page_token": "opaque/page=="}

    for binary in ("git", "node", "npm"):
        assert docker("run", "--rm", "--network", "none", "--entrypoint", binary, image, "--version").strip()

    token = secrets.token_hex(32)
    container = docker("run", "--rm", "-d", "-p", "127.0.0.1::8080",
                       "-e", "LARK_MCP_HTTP_TOKEN=" + token, image, "--http").strip()
    try:
        url = "http://" + docker("port", container, "8080/tcp").strip() + "/mcp"
        for attempt in range(25):
            try:
                query(url, requests[0], 401)
                break
            except (URLError, ConnectionError, TimeoutError):
                if attempt == 24:
                    raise
                time.sleep(0.2)
        query(url, requests[0], 403, token, "https://example.invalid")
        query(url, notification, 202, token)
        for message in requests:
            if message.get("id") in (1, 2, 3, 4, 5, 6, 8, 9, 15, 16, 17, 33, 34, 35):
                assert query(url, message, 200, token) == responses[message["id"]]
        verify_catalog_pages(url, token, packed_catalog)
        start = query(url, rpc(21, "tools/call", {"name": "lark_cmd_apps", "arguments": {
            "argv": ["+init", "--help"], "background": True,
        }}), 200, token)["result"]["structuredContent"]
        params = {"job_id": start["job_id"], "stdout_cursor": 0, "stderr_cursor": 0}
        output = ""
        for attempt in range(40):
            poll = query(url, rpc(22, "tools/call", {"name": "lark_cli_job_poll", "arguments": params}), 200, token)["result"]["structuredContent"]
            output += poll.get("stdout", "")
            params.update(stdout_cursor=poll["stdout_cursor"], stderr_cursor=poll["stderr_cursor"])
            if poll["state"] == "finished":
                assert poll["exit_code"] == 0, poll
                break
            time.sleep(0.05)
        else:
            raise AssertionError("background command did not finish")
        assert "Usage:" in output
    finally:
        docker("rm", "-f", container)
    print(f"Verified Lark CLI {version}, {len(packed_catalog['commands'])} catalog paths, stdio and HTTP, document-only tool isolation, typed and raw calls, file transfer, background jobs, and MCP Skills")


if __name__ == "__main__":
    main(*sys.argv[1:])
