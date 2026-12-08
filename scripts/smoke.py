#!/usr/bin/env python3
"""Verify the actual release image on its native runner without live credentials."""

import hashlib
import json
import secrets
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

EXTENSION = "io.modelcontextprotocol/skills"
GUIDE_TOOL = "lark_get_skill_guide"
DOC_SKILL = "skill://lark-cli-mcp/lark-doc/SKILL.md"
DOC_REFERENCE = "skill://lark-cli-mcp/lark-doc/references/lark-doc-fetch.md"
FAKE_DOC = "https://example.feishu.cn/wiki/WikiDocTokenTest"


def docker(*args, input=None):
    return subprocess.run(["docker", *args], input=input, check=True, text=True, capture_output=True, timeout=60).stdout


def rpc(request_id, method, params=None):
    return {"jsonrpc": "2.0", "id": request_id, "method": method, "params": params or {}}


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


def main(image, version):
    cli_version = docker("run", "--rm", "--network", "none", "--entrypoint", "/usr/local/bin/lark-cli", image, "--version")
    assert cli_version.strip() == f"lark-cli version {version}", cli_version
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
    ]
    payload = "".join(json.dumps(item) + "\n" for item in requests)
    results = [json.loads(line) for line in docker("run", "--rm", "--network", "none", "-i", image, input=payload).splitlines()]
    assert [item["id"] for item in results] == [item["id"] for item in requests if "id" in item]
    responses = {item["id"]: item for item in results}
    info = responses[1]["result"]
    assert info["serverInfo"] == {"name": "lark-cli-mcp", "version": version}
    assert info["capabilities"]["extensions"][EXTENSION] == {}
    tools = {tool["name"]: tool for tool in responses[2]["result"]["tools"]}
    assert set(tools) == {GUIDE_TOOL, "lark_docs_fetch", "lark_docs_update"}
    assert tools[GUIDE_TOOL]["annotations"]["readOnlyHint"]
    assert tools[GUIDE_TOOL]["description"].startswith("CALL THIS FIRST")
    assert tools["lark_docs_update"]["annotations"]["destructiveHint"]
    for name in ("lark_docs_fetch", "lark_docs_update"):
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

    dry_run = rpc(14, "tools/call", {"name": "lark_docs_update", "arguments": {
        "doc": FAKE_DOC, "command": "append", "content": "A & B\nSecond line <example>",
        "revision_id": 12, "dry_run": True,
    }})
    line = docker("run", "--rm", "--network", "none", "-i",
                  "-e", "LARKSUITE_CLI_APP_ID=dry-run",
                  "-e", "LARKSUITE_CLI_APP_SECRET=dry-run-secret",
                  "-e", "LARKSUITE_CLI_USER_ACCESS_TOKEN=dry-run-user-token", image,
                  input=json.dumps(dry_run) + "\n")
    preview = json.loads(line)["result"]
    assert not preview["isError"], preview
    output = json.loads(preview["content"][0]["text"])
    assert output["ok"] and output["dry_run"] and output["identity"] == "user"
    body = output["data"]["api"][0]["body"]
    assert body["revision_id"] == 12
    assert body["content"] == "<p>A &amp; B</p><p>Second line &lt;example&gt;</p>"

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
            if message.get("id") in (1, 2, 3, 4, 5, 6, 8, 9):
                assert query(url, message, 200, token) == responses[message["id"]]
    finally:
        docker("rm", "-f", container)
    print(f"Verified Lark CLI {version}, stdio and HTTP, skill integrity and tool fallback, and an offline edit preview")


if __name__ == "__main__":
    main(*sys.argv[1:])
