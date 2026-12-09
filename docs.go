package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	createTool = "lark_docs_create"
	searchTool = "lark_docs_search"
	fetchTool  = "lark_docs_fetch"
	updateTool = "lark_docs_update"
	deleteTool = "lark_docs_delete"
	maxText    = 96 << 10
)

var documentToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func textField(description string, limit int) M {
	return M{"type": "string", "description": description, "maxLength": limit}
}

func choice(description string, values ...string) M {
	return M{"type": "string", "description": description, "enum": values}
}

func documentTools() []M {
	doc := textField("A /docx/ or /wiki/ URL, or its document token.", 2048)
	revision := M{"type": "integer", "minimum": -1, "description": "Document revision ID. Omit for the latest revision."}
	return []M{
		{
			"name":        createTool,
			"description": "Create a Feishu or Lark cloud document as the authorized user. Supply a title and optional plain-text paragraphs. Omit parent_token to use the CLI's default destination.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"title"}, "properties": M{
				"title":        textField("Document title.", 255),
				"content":      textField("Optional plain text with newline-separated paragraphs.", maxText),
				"parent_token": textField("Optional destination folder or Wiki node token.", 128),
				"dry_run":      M{"type": "boolean", "description": "Preview the CLI request."},
			}},
			"annotations": M{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": true},
		},
		{
			"name":        searchTool,
			"description": "Search cloud documents, Wiki pages and files by keyword using the authorized user's access. Use the returned page_token to continue the same search.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"query"}, "properties": M{
				"query":      textField("Search keyword, up to 30 Unicode characters.", 30),
				"page_size":  M{"type": "integer", "minimum": 1, "maximum": 20, "default": 15},
				"page_token": textField("Pagination token from the previous result.", 1024),
				"dry_run":    M{"type": "boolean", "description": "Preview the search request."},
			}},
			"annotations": M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		},
		{
			"name":        fetchTool,
			"description": "Read a Feishu or Lark cloud document as the authorized user. Use outline, section, range, or keyword to limit the result.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"doc"}, "properties": M{
				"doc": doc, "doc_format": choice("Content format.", "xml", "markdown"),
				"scope":          choice("Read scope.", "full", "outline", "section", "range", "keyword"),
				"detail":         choice("Include block IDs or editing metadata.", "simple", "with-ids", "full"),
				"keyword":        textField("Keyword for keyword scope.", 512),
				"start_block_id": textField("Start block ID for section or range.", 128),
				"end_block_id":   textField("End block ID for range.", 128),
				"max_depth":      M{"type": "integer", "minimum": -1},
				"revision_id":    revision,
			}},
			"annotations": M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		},
		{
			"name":        updateTool,
			"description": "Edit an existing cloud document with plain text. Fetch the relevant content and block IDs first. Supply revision_id to target the version you read. str_replace replaces matching inline text, append adds paragraphs, and block operations target one block.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"doc", "command", "content"}, "properties": M{
				"doc": doc, "command": choice("Edit operation.", "str_replace", "append", "block_replace", "block_insert_after"),
				"content":     textField("Plain text, with newline-separated paragraphs for block edits. An empty string removes matching text in str_replace.", maxText),
				"pattern":     textField("Exact single-line text to match in str_replace.", 1024),
				"block_id":    textField("Target block for block_replace or block_insert_after.", 128),
				"revision_id": revision,
				"dry_run":     M{"type": "boolean", "description": "Preview the CLI request."},
			}},
			"annotations": M{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
		},
		{
			"name":        deleteTool,
			"description": "Delete a Docx document as the authorized user. Drive moves the document to the recycle bin. Wiki deletion is irreversible and moves direct child pages up to the parent. Preview with dry_run and set confirm only after the user approves the specific document.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"doc"}, "properties": M{
				"doc":     textField("A Docx token, a /docx/ URL, or a /wiki/ URL for the Docx document.", 2048),
				"confirm": M{"type": "boolean", "description": "Confirm deletion of this document."},
				"dry_run": M{"type": "boolean", "description": "Preview the CLI request."},
			}},
			"annotations": M{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
		},
		documentHistoryTool(doc),
	}
}

type createArgs struct {
	Title       string `json:"title"`
	Content     string `json:"content"`
	ParentToken string `json:"parent_token"`
	DryRun      bool   `json:"dry_run"`
}

type searchArgs struct {
	Query     string `json:"query"`
	PageSize  *int   `json:"page_size"`
	PageToken string `json:"page_token"`
	DryRun    bool   `json:"dry_run"`
}

type fetchArgs struct {
	Doc        string `json:"doc"`
	Format     string `json:"doc_format"`
	Scope      string `json:"scope"`
	Detail     string `json:"detail"`
	Keyword    string `json:"keyword"`
	StartBlock string `json:"start_block_id"`
	EndBlock   string `json:"end_block_id"`
	MaxDepth   *int   `json:"max_depth"`
	Revision   *int64 `json:"revision_id"`
}

type updateArgs struct {
	Doc      string  `json:"doc"`
	Command  string  `json:"command"`
	Content  *string `json:"content"`
	Pattern  string  `json:"pattern"`
	BlockID  string  `json:"block_id"`
	Revision *int64  `json:"revision_id"`
	DryRun   bool    `json:"dry_run"`
}

type deleteArgs struct {
	Doc     string `json:"doc"`
	Confirm bool   `json:"confirm"`
	DryRun  bool   `json:"dry_run"`
}

func documentReference(doc string) (kind, token string) {
	if documentToken.MatchString(doc) {
		return "docx", doc
	}
	if len(doc) > 2048 || strings.ContainsAny(doc, "\x00\r\n\t ") {
		return "", ""
	}
	u, err := url.Parse(doc)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawPath != "" {
		return "", ""
	}
	kind, token, ok := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if !ok || (kind != "docx" && kind != "wiki") || !documentToken.MatchString(token) {
		return "", ""
	}
	return kind, token
}

func validDoc(doc string) bool {
	_, token := documentReference(doc)
	return token != ""
}

func validateChoice(value string, choices ...string) bool {
	if value == "" {
		return true
	}
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

func appendFlag(argv []string, name, value string) []string {
	if value == "" {
		return argv
	}
	return append(argv, "--"+name+"="+value)
}

func revisionFlag(argv []string, revision *int64) ([]string, error) {
	if revision == nil {
		return argv, nil
	}
	if *revision < -1 {
		return nil, errors.New("revision_id must be at least -1")
	}
	return appendFlag(argv, "revision-id", strconv.FormatInt(*revision, 10)), nil
}

func (p createArgs) commandLine() ([]string, string, error) {
	title := strings.TrimSpace(p.Title)
	if title == "" || utf8.RuneCountInString(title) > 255 || strings.ContainsAny(title, "\x00\r\n") {
		return nil, "", errors.New("title must be a single line of at most 255 characters")
	}
	if len(p.Content) > maxText || strings.ContainsRune(p.Content, 0) {
		return nil, "", errors.New("content must be plain text within the size limit")
	}
	if p.ParentToken != "" && !documentToken.MatchString(p.ParentToken) {
		return nil, "", errors.New("invalid parent_token")
	}
	argv := []string{"docs", "+create", "--as=user", "--doc-format=xml", "--title=" + title}
	argv = appendFlag(argv, "parent-token", p.ParentToken)
	if p.DryRun {
		argv = append(argv, "--dry-run")
	}
	if strings.TrimSpace(p.Content) == "" {
		return argv, "", nil
	}
	return append(argv, "--content=-"), paragraphsXML(p.Content), nil
}

func (p searchArgs) commandLine() ([]string, error) {
	query := strings.TrimSpace(p.Query)
	if query == "" || utf8.RuneCountInString(query) > 30 || strings.ContainsAny(query, "\x00\r\n") {
		return nil, errors.New("query must be a single line of at most 30 characters")
	}
	if len(p.PageToken) > 1024 || strings.ContainsAny(p.PageToken, "\x00\r\n") {
		return nil, errors.New("invalid page_token")
	}
	argv := []string{"drive", "+search", "--as=user", "--format=json", "--query=" + query}
	argv = appendFlag(argv, "page-token", p.PageToken)
	if p.PageSize != nil {
		if *p.PageSize < 1 || *p.PageSize > 20 {
			return nil, errors.New("page_size must be between 1 and 20")
		}
		argv = appendFlag(argv, "page-size", strconv.Itoa(*p.PageSize))
	}
	if p.DryRun {
		argv = append(argv, "--dry-run")
	}
	return argv, nil
}

func (p fetchArgs) commandLine() ([]string, error) {
	if !validDoc(p.Doc) {
		return nil, errors.New("doc must be a document token or HTTPS /docx/ or /wiki/ URL")
	}
	if !validateChoice(p.Format, "xml", "markdown") ||
		!validateChoice(p.Scope, "full", "outline", "section", "range", "keyword") ||
		!validateChoice(p.Detail, "simple", "with-ids", "full") {
		return nil, errors.New("invalid doc_format, scope, or detail")
	}
	if len(p.Keyword) > 512 || strings.ContainsRune(p.Keyword, 0) ||
		(p.StartBlock != "" && !documentToken.MatchString(p.StartBlock)) ||
		(p.EndBlock != "" && !documentToken.MatchString(p.EndBlock)) {
		return nil, errors.New("invalid keyword or block ID")
	}
	argv := []string{"docs", "+fetch", "--as=user", "--doc=" + p.Doc}
	argv = appendFlag(argv, "doc-format", p.Format)
	argv = appendFlag(argv, "scope", p.Scope)
	argv = appendFlag(argv, "detail", p.Detail)
	argv = appendFlag(argv, "keyword", p.Keyword)
	argv = appendFlag(argv, "start-block-id", p.StartBlock)
	argv = appendFlag(argv, "end-block-id", p.EndBlock)
	if p.MaxDepth != nil {
		if *p.MaxDepth < -1 {
			return nil, errors.New("max_depth must be at least -1")
		}
		argv = appendFlag(argv, "max-depth", strconv.Itoa(*p.MaxDepth))
	}
	return revisionFlag(argv, p.Revision)
}

var inlineMarkdown = strings.NewReplacer(
	"\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]",
	"|", "\\|", "$", "\\$", "&", "&amp;", "<", "&lt;", ">", "&gt;",
)

func (p updateArgs) commandLine() ([]string, string, error) {
	if !validDoc(p.Doc) {
		return nil, "", errors.New("doc must be a document token or HTTPS /docx/ or /wiki/ URL")
	}
	if p.Content == nil || len(*p.Content) > maxText || strings.ContainsRune(*p.Content, 0) {
		return nil, "", errors.New("content must be plain text within the size limit")
	}
	argv := []string{"docs", "+update", "--as=user", "--doc=" + p.Doc, "--command=" + p.Command, "--content=-"}
	if p.DryRun {
		argv = append(argv, "--dry-run")
	}
	text := strings.ReplaceAll(*p.Content, "\r\n", "\n")
	switch p.Command {
	case "str_replace":
		if strings.TrimSpace(p.Pattern) == "" || len(p.Pattern) > 1024 || strings.ContainsAny(p.Pattern+text, "\r\n\x00") || p.BlockID != "" {
			return nil, "", errors.New("str_replace requires single-line pattern and content")
		}
		argv = append(argv, "--doc-format=markdown", "--pattern="+inlineMarkdown.Replace(p.Pattern))
		argv, err := revisionFlag(argv, p.Revision)
		return argv, inlineMarkdown.Replace(text), err
	case "append":
		if p.BlockID != "" || p.Pattern != "" {
			return nil, "", errors.New("append takes content without pattern or block_id")
		}
	case "block_replace", "block_insert_after":
		if !documentToken.MatchString(p.BlockID) || p.Pattern != "" {
			return nil, "", errors.New("the block operation requires one block_id")
		}
		argv = appendFlag(argv, "block-id", p.BlockID)
	default:
		return nil, "", errors.New("unknown document update command")
	}
	if strings.TrimSpace(text) == "" {
		return nil, "", errors.New("block content must not be empty")
	}
	argv = append(argv, "--doc-format=xml")
	argv, err := revisionFlag(argv, p.Revision)
	return argv, paragraphsXML(text), err
}

func (p deleteArgs) commandLine() ([]string, error) {
	kind, token := documentReference(p.Doc)
	if token == "" {
		return nil, errors.New("doc must be a Docx token or HTTPS /docx/ or /wiki/ URL")
	}
	if !p.DryRun && !p.Confirm {
		return nil, errors.New("set confirm to true after the user approves deletion of this document, or use dry_run to preview")
	}
	argv := []string{"drive", "+delete", "--as=user", "--file-token=" + token, "--type=docx"}
	if kind == "wiki" {
		argv = []string{"wiki", "+node-delete", "--as=user", "--node-token=" + token, "--obj-type=docx", "--include-children=false"}
	}
	if p.DryRun {
		return append(argv, "--dry-run"), nil
	}
	return append(argv, "--yes"), nil
}

func paragraphsXML(text string) string {
	var body strings.Builder
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		fmt.Fprintf(&body, "<p>%s</p>", html.EscapeString(line))
	}
	return body.String()
}

func (a *adapter) callDocument(ctx context.Context, name string, args json.RawMessage) M {
	var argv []string
	var stdin string
	var err error
	timeout := 45 * time.Second
	switch name {
	case createTool:
		var p createArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid create arguments", true)
		}
		argv, stdin, err = p.commandLine()
	case searchTool:
		var p searchArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid search arguments", true)
		}
		argv, err = p.commandLine()
	case fetchTool:
		var p fetchArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid fetch arguments", true)
		}
		argv, err = p.commandLine()
	case updateTool:
		var p updateArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid update arguments", true)
		}
		argv, stdin, err = p.commandLine()
	case deleteTool:
		var p deleteArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid delete arguments", true)
		}
		argv, err = p.commandLine()
		// The Wiki shortcut can spend up to a minute polling an accepted deletion.
		timeout = 90 * time.Second
	case historyTool:
		var p historyArgs
		if decodeArgs(args, &p) != nil {
			return toolResult("invalid history arguments", true)
		}
		argv, err = p.commandLine()
	default:
		return toolResult("unknown document tool", true)
	}
	if err != nil {
		return toolResult(err.Error(), true)
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := runCLI(callCtx, a.bin, argv, stdin, "", maxOutput)
	stdout, stderr, callErr := out.stdout, out.stderr, out.err
	if callCtx.Err() != nil {
		return toolResult("Lark CLI call timed out or was canceled", true)
	}
	if stdout.overflow {
		return toolResult("Lark CLI result exceeded the size limit. Use a narrower read scope or check the document revision.", true)
	}
	var envelope struct {
		OK   *bool `json:"ok"`
		Data struct {
			Result string `json:"result"`
			Failed bool   `json:"failed"`
		} `json:"data"`
	}
	if json.Unmarshal(stdout.Bytes(), &envelope) != nil || envelope.OK == nil {
		// Lark CLI writes structured command errors to stderr. Only relay its
		// error envelope, so unrelated diagnostic output stays out of MCP.
		var failure struct {
			OK    *bool           `json:"ok"`
			Error json.RawMessage `json:"error"`
		}
		if callErr != nil && !stderr.overflow && json.Unmarshal(stderr.Bytes(), &failure) == nil &&
			failure.OK != nil && !*failure.OK && len(failure.Error) > 0 {
			return toolResult(strings.TrimSpace(stderr.String()), true)
		}
		return toolResult("Lark CLI returned no usable JSON. Check the configured Lark CLI profile.", true)
	}
	failed := callErr != nil || !*envelope.OK || envelope.Data.Failed || envelope.Data.Result == "partial_success" || envelope.Data.Result == "failed"
	if name == historyTool && !failed {
		return a.historyResult(callCtx, stdout.Bytes())
	}
	return toolResult(strings.TrimSpace(stdout.String()), failed)
}
