# lark-cli-mcp

飞书和 Lark 官方 [`lark-cli`](https://github.com/larksuite/cli) 的非官方 MCP 适配器。用 MCP 按需调用官方快捷命令、类型化 API 命令、原始 API、授权和 CLI 配置等功能。支持 stdio 和带鉴权的 Streamable HTTP，镜像提供 Linux amd64 和 arm64，版本与官方 CLI 对齐。

## 工具

| 工具 | 用途 |
| --- | --- |
| `lark_cmd_<命令组>` | 由同镜像里的 CLI 实时发现并注册，例如 `lark_cmd_calendar`、`lark_cmd_im`、`lark_cmd_base`、`lark_cmd_wiki` |
| `lark_cli_call` | 按原样运行完整的 CLI 参数数组，包含 `api`、`auth`、`config`、`event` 等入口 |
| `lark_cli_catalog` | 分页搜索随镜像生成的官方命令目录，按原生命令路径查询参数及上游 Schema |
| `lark_cli_help` | 查看任一命令的官方帮助。省略 `command` 即列出一级命令 |
| `lark_cli_schema_list` / `lark_cli_schema_get` | 按前缀分页查找类型化 API，再读取所需接口的参数、响应和权限信息 |
| `lark_docs_create` | 以授权用户身份创建文档，可指定标题、纯文本和目标父级 |
| `lark_docs_search` | 以授权用户身份按关键词搜索云文档、知识库和云盘文件，支持分页 |
| `lark_docs_fetch` | 以授权用户身份读取 `/docx/` 或 `/wiki/` 文档，支持按目录、章节、块范围和关键词读取 |
| `lark_docs_update` | 在文末追加纯文本、替换行内文本、替换单块或在单块后插入。可用 `dry_run` 预览操作，用 `revision_id` 指定读取时的版本 |
| `lark_docs_delete` | 删除云空间或知识库中的 Docx 文档，支持 `dry_run`。实际删除需传 `confirm: true`。删除知识库文档会将直接子页面移至上一级 |
| `lark_docs_history_list` | 以授权用户身份分页查询 Docx 或知识库中文档的编辑历史，返回修订号、编辑人 ID 和修改时间。用户可见的编辑人姓名按 ID 返回。飞书要求用户具有该文档的编辑权限 |
| `lark_get_skill_guide` | 供只支持工具调用的客户端查阅官方 skill 和关联说明 |
| `lark_cli_job_poll` / `lark_cli_job_cancel` | 跟踪后台 CLI 命令、增量读取输出或取消命令 |

在 Gateway 的工具名单中按场景启用对应工具。例如只使用日历时启用 `lark_cmd_calendar`、帮助和 guide。通用的 `lark_cli_call` 可跨命令组，适合需要完整 CLI 权限的客户端。实际访问仍由飞书应用权限和当前 CLI 身份决定。

文档专用 Gateway 可通过 catalog 的 `env` 传入 `LARK_MCP_DOCS_ONLY=1`，并在 Gateway 的工具名单中按需启用 `lark_docs_*` 工具。

在完整模式中，通过 `lark_cli_catalog` 的 `query` 按词搜索命令，使用 `next_cursor` 查看下一页。传入 `command` 可读取 `metadata.flags`，以及类型化 API 的 `metadata.schema.inputSchema` 和 `metadata.schema.outputSchema`。快捷命令和内置命令附官方 flags，可用 `lark_cli_help` 查看完整用法。

MCP 展示的描述最多 512 字符，去掉已在输入 Schema 中定义的同名参数条目，并在末尾提示先读取对应的官方 skill。`lark_cli_schema_get` 支持 `raw: true` 返回官方 Schema 原文。`lark_cli_help` 在 `description` 提供简短说明，在 `stdout` 提供完整官方帮助。

### 调用示例

```json
{"name":"lark_cli_catalog","arguments":{"query":"document history","limit":10}}
{"name":"lark_cli_catalog","arguments":{"command":["docs","+history-list"]}}
{"name":"lark_cli_catalog","arguments":{"command":["calendar","events","get"]}}
{"name":"lark_cli_help","arguments":{"command":["calendar","events","get"]}}
{"name":"lark_cli_schema_list","arguments":{"prefix":"calendar.events","limit":10}}
{"name":"lark_cli_schema_get","arguments":{"method":"calendar.events.get"}}
{"name":"lark_cmd_calendar","arguments":{"argv":["events","get","--calendar-id","primary","--event-id","event_id","--dry-run"]}}
{"name":"lark_cli_call","arguments":{"argv":["api","GET","/open-apis/calendar/v4/calendars","--dry-run"]}}
```

命令工具接收原生 `argv` 和可选的 `stdin`，返回退出码、stdout 和 stderr。需要实时事件或等待浏览器授权时，传 `background: true` 启动任务，再用 `lark_cli_job_poll` 读取新输出。将上一次返回的两个 cursor 传给下一次轮询。后台任务默认 300 秒超时，设置 `timeout_seconds: 0` 可持续到取消。需要输入的命令可使用官方的非交互参数，例如 `auth login --scope … --no-wait --json`。

单次调用可用 `files` 传入相对路径到 Base64 内容的映射，用 `read_files` 返回同一临时工作区中的输出文件。较大的文件和需要在多次命令间共享的文件可放在服务的 `/data` 卷内，使用原生 CLI 文件参数。镜像包含官方应用开发命令所需的 Git 和 Node.js 工具。CLI 和 skill 通过镜像发布一起升级，平台专属命令的运行环境由官方 CLI 决定。

## Docker MCP Gateway

从 [GitHub Release](https://github.com/tellok/lark-cli-mcp/releases) 下载与版本相符的 `lark-cli.yaml`。它引用通过双架构验证的 OCI digest。以下命令在运行 Gateway 的 Docker daemon 上使用。

```sh
IMAGE=ghcr.io/tellok/lark-cli-mcp:v1.0.100
docker volume create lark-cli-mcp-data

docker run --rm -it --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" config init --new --brand feishu

docker run --rm -it --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" auth login --domain all

docker run --rm --mount source=lark-cli-mcp-data,target=/data \
  --entrypoint /usr/local/bin/lark-cli "$IMAGE" auth status --json --verify
```

在飞书或 Lark 中确认应用配置和用户授权。Lark 国际版用 `--brand lark`。`--domain all` 申请 CLI 的全部业务域权限，实际授予的权限由应用配置、用户确认和企业审批决定。下游可调用的 MCP 工具由适配器模式和 Gateway 白名单决定。命名卷保存 CLI 配置、用户凭证和加密密钥。不同身份使用不同的卷，并在 catalog 对应修改卷名。 [飞书官方 CLI 指南](https://open.feishu.cn/document/mcp_open_tools/feishu-cli-let-ai-actually-do-your-work-in-feishu)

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

设置 `LARK_MCP_HTTP_TOKEN` 后用 `--http` 启动同一镜像。该 token 用于 MCP 客户端鉴权，和飞书登录凭证分别管理。支持带 Bearer 的无状态 JSON POST `/mcp`。同机网关可用 `LARK_MCP_HTTP_HOST=127.0.0.1` 限定监听地址。需要浏览器访问时，通过 `LARK_MCP_ALLOWED_ORIGIN` 设置一个允许的完整 Origin。

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  --mount source=lark-cli-mcp-data,target=/data \
  -e LARK_MCP_HTTP_TOKEN "$IMAGE" --http
```

## 版本与发布

适配器改动推送到 `main` 并通过 CI 后，会用最新的官方稳定 CLI 版本自动重建镜像，更新对应的 Git tag、GitHub Release 和 GHCR 标签。只改 `README.md` 时跳过发布。

构建从对应上游 commit 导出官方命令树，核对镜像中 CLI 的版本、补全和类型化 Schema，再打包命令目录及 Skill。amd64 和 arm64 分别验证完整目录的分页结果和 MCP 调用。两个架构都通过，且目录和 Skill 的校验和一致后，发布任务才会将已验证的镜像写入 GHCR 并更新 Release。

发布工作流每天约 03:37（UTC+8）检查 [官方稳定 Release](https://github.com/larksuite/cli/releases/latest)，发现新版本时自动构建和发布。已有同版本的 Release 时，定时检查跳过构建。手动运行可勾选 `rebuild` 重新发布同版本，也可以用 `lark-cli-published` 仓库事件触发版本检查。

GHCR 的 `vX.Y.Z`、`X.Y.Z` 和 `latest` 指向同一多架构镜像。仓库 Release 使用同一个上游版本号，附上游发布说明和按 digest 固定的 `lark-cli.yaml`。 [发布流水线](https://github.com/tellok/lark-cli-mcp/actions/workflows/publish.yml)

适配器使用 MIT 许可证。官方 CLI 与 skill 的版权及 MIT 文本见 `UPSTREAM-LICENSE`。
