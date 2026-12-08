# lark-cli-mcp

飞书和 Lark 官方 [`lark-cli`](https://github.com/larksuite/cli) 的非官方 MCP 适配器，支持 stdio 和带鉴权的 Streamable HTTP。容器提供 Linux amd64 和 arm64 镜像，CLI 与适配器使用相同的上游版本号。

## 工具

| 工具 | 用途 |
| --- | --- |
| `lark_docs_fetch` | 以授权用户身份读取 `/docx/` 或 `/wiki/` 文档，支持按目录、章节、块范围和关键词读取 |
| `lark_docs_update` | 在文末追加纯文本、替换行内文本、替换单块或在单块后插入。可用 `dry_run` 预览操作，用 `revision_id` 指定读取时的版本 |
| `lark_get_skill_guide` | 供只支持工具调用的客户端查阅官方 skill 和关联说明 |

读取和写入分别交给官方 CLI 的 `docs +fetch` 和 `docs +update`，沿用飞书应用授权和文档权限。写入返回上游结果和警告，部分成功也会在 MCP 层标为错误，避免把不完整的更改视为成功。

## Docker MCP Gateway

从 [GitHub Release](https://github.com/tellok/lark-cli-mcp/releases) 下载与版本相符的 `lark-cli.yaml`。它引用通过双架构验证的 OCI digest。以下命令在运行 Gateway 的 Docker daemon 上使用。

```sh
IMAGE=ghcr.io/tellok/lark-cli-mcp:v1.0.100
docker volume create lark-cli-mcp-data

docker run --rm -it --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" config init --new --brand feishu

docker run --rm -it --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" auth login \
  --scope "docx:document:readonly docx:document:write_only"

docker run --rm --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" auth status --json --verify
```

在飞书或 Lark 中确认应用配置和用户授权。Lark 国际版用 `--brand lark`。只读接入时，申请 `docx:document:readonly` 并在 Gateway 工具名单中放行 `lark_docs_fetch` 和所需的 guide 工具。命名卷保存 CLI 配置、用户凭证和加密密钥。不同身份使用不同的卷，并在 catalog 对应修改卷名。 [飞书官方 CLI 指南](https://open.feishu.cn/document/mcp_open_tools/feishu-cli-let-ai-actually-do-your-work-in-feishu)

```sh
mkdir -p "${DOCKER_CONFIG:-$HOME/.docker}/mcp/catalogs"
cp ./lark-cli.yaml "${DOCKER_CONFIG:-$HOME/.docker}/mcp/catalogs/lark-cli.yaml"
docker mcp gateway run --catalog lark-cli.yaml --servers lark-cli --transport stdio
```

## MCP Skills 和工具回退

镜像从 CLI 同版本的上游 Git tag 打包官方 `skills/`。[SEP-2640](https://modelcontextprotocol.io/seps/2640-skills-extension) 客户端可通过 `io.modelcontextprotocol/skills` 扩展商议能力，用 `skills/list`、`skills/get` 和 `resources/read` 按需读取。每个文件的 URI、字节数和 SHA-256 都来自原始内容。

Gateway 或客户端只转发工具时，调用 `lark_get_skill_guide`。

| 参数 | 结果 |
| --- | --- |
| `{}` | 列出镜像里的 skill |
| `{"skill":"lark-shared"}` | 读取身份和授权说明 |
| `{"skill":"lark-doc"}` | 读取云文档 skill |
| `{"skill":"lark-doc","file":"references/lark-doc-fetch.md"}` | 读取该 skill 引用的文档 |

guide 只读取镜像内的说明文件。原生 skill 激活及其批准由支持扩展的客户端负责。

## Streamable HTTP

设置 `LARK_MCP_HTTP_TOKEN` 后用 `--http` 启动同一镜像。该 token 用于 MCP 客户端鉴权，和飞书登录凭证分别管理。支持带 Bearer 的无状态 JSON POST `/mcp`。需要浏览器访问时，通过 `LARK_MCP_ALLOWED_ORIGIN` 设置一个允许的完整 Origin。

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  --mount source=lark-cli-mcp-data,target=/data \
  -e LARK_MCP_HTTP_TOKEN "$IMAGE" --http
```

## 版本与发布

发布工作流每天约 03:37（UTC+8）检查 [官方稳定 Release](https://github.com/larksuite/cli/releases/latest)，也支持手动运行和 `lark-cli-published` 仓库事件。已有同版本的 Release 时跳过。构建验证官方二进制校验和、skill Git commit 和许可证，双架构分别测试 stdio、HTTP、skill 读取与代理写入预览后再发布。

GHCR 的 `vX.Y.Z`、`X.Y.Z` 和 `latest` 指向同一多架构镜像。仓库 Release 使用同一个上游版本号，附上游发布说明和按 digest 固定的 `lark-cli.yaml`。 [发布流水线](https://github.com/tellok/lark-cli-mcp/actions/workflows/publish.yml)

适配器使用 MIT 许可证。官方 CLI 与 skill 的版权及 MIT 文本见 `UPSTREAM-LICENSE`。
