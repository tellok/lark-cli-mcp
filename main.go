package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
)

var version = "dev"
var cliVersion = ""
var cliRevision = ""

const (
	serverName = "lark-cli-mcp"
	cliPath    = "/usr/local/bin/lark-cli"
	maxRequest = 512 << 10
)

type M = map[string]any

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type adapter struct {
	bin           string
	skills        *skillPack
	catalog       cliCatalog
	commands      *commandCatalog
	jobs          *cliJobs
	documentsOnly bool
}

func protocolSupported(v string) bool {
	switch v {
	case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		return true
	default:
		return false
	}
}

func (a *adapter) respond(ctx context.Context, r request) (any, int, string) {
	switch r.Method {
	case "initialize":
		var p struct{ ProtocolVersion string }
		if err := json.Unmarshal(r.Params, &p); err != nil {
			return nil, -32602, "invalid initialize parameters"
		}
		if !protocolSupported(p.ProtocolVersion) {
			p.ProtocolVersion = "2025-11-25"
		}
		caps := M{"tools": M{}}
		result := M{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    caps,
			"serverInfo":      M{"name": serverName, "version": version},
		}
		if a.skills != nil && !a.documentsOnly {
			caps["resources"] = M{}
			caps["extensions"] = M{skillsExtension: M{}}
			result["instructions"] = "Use lark_cli_help or lark_cli_schema_list to discover commands. Read lark-shared and the skill for the selected domain via MCP Skills or lark_get_skill_guide."
		}
		if a.commands != nil && !a.documentsOnly {
			instructions := "Use lark_cli_catalog to search all official CLI commands and look up flags and schemas. Use lark_cli_help for full official help."
			if a.skills != nil {
				instructions += " Read lark-shared and the skill for the selected domain via MCP Skills or lark_get_skill_guide."
			}
			result["instructions"] = instructions
		}
		return result, 0, ""
	case "ping":
		return M{}, 0, ""
	case "skills/list", "skills/get", "resources/list", "resources/templates/list", "resources/read":
		if a.documentsOnly {
			return nil, -32601, "method not found"
		}
		return a.skills.rpc(r)
	case "tools/list":
		tools := documentTools()
		if !a.documentsOnly {
			tools = a.skills.guideDescriptions(append(tools, a.cliTools()...))
		}
		return M{"tools": tools}, 0, ""
	case "tools/call":
		var p struct {
			Name      string
			Arguments json.RawMessage
		}
		if json.Unmarshal(r.Params, &p) != nil || p.Name == "" {
			return nil, -32602, "invalid tool parameters"
		}
		switch p.Name {
		case createTool, searchTool, fetchTool, updateTool, deleteTool, historyTool:
			return a.callDocument(ctx, p.Name, p.Arguments), 0, ""
		}
		if a.documentsOnly {
			return nil, -32602, "unknown tool"
		}
		if p.Name == guideName && a.skills != nil {
			var args M
			if len(p.Arguments) > 0 && json.Unmarshal(p.Arguments, &args) != nil {
				return toolResult("expected a guide arguments object", true), 0, ""
			}
			return a.skills.guide(args), 0, ""
		}
		if response, ok := a.callCLITool(ctx, p.Name, p.Arguments); ok {
			return response, 0, ""
		}
		return nil, -32602, "unknown tool"
	default:
		return nil, -32601, "method not found"
	}
}

func rpcErrorValue(id json.RawMessage, code int, message string) M {
	return M{"jsonrpc": "2.0", "id": id, "error": M{"code": code, "message": message}}
}

func parseRequest(payload []byte) (request, M) {
	var r request
	if !json.Valid(payload) {
		return r, rpcErrorValue(nil, -32700, "parse error")
	}
	if json.Unmarshal(payload, &r) != nil || r.JSONRPC != "2.0" || r.Method == "" {
		return r, rpcErrorValue(nil, -32600, "invalid request")
	}
	if len(r.ID) != 0 && r.ID[0] != '"' && r.ID[0] != '-' && (r.ID[0] < '0' || r.ID[0] > '9') {
		return r, rpcErrorValue(nil, -32600, "invalid request ID")
	}
	return r, nil
}

func (a *adapter) reply(ctx context.Context, r request) M {
	result, code, message := a.respond(ctx, r)
	if code != 0 {
		return rpcErrorValue(r.ID, code, message)
	}
	return M{"jsonrpc": "2.0", "id": r.ID, "result": result}
}

func (a *adapter) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 64<<10), maxRequest)
	w := json.NewEncoder(out)
	for s.Scan() {
		if len(bytes.TrimSpace(s.Bytes())) == 0 {
			continue
		}
		r, response := parseRequest(s.Bytes())
		if response == nil {
			if len(r.ID) == 0 {
				continue
			}
			response = a.reply(ctx, r)
		}
		if err := w.Encode(response); err != nil {
			return err
		}
	}
	return s.Err()
}

func toolResult(text string, isError bool) M {
	return M{"content": []M{{"type": "text", "text": text}}, "isError": isError}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println(version)
		return nil
	}
	if len(args) > 1 || (len(args) == 1 && args[0] != "--http") {
		return errors.New("usage: lark-cli-mcp [--version|--http]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &adapter{bin: cliPath, jobs: newCLIJobs(ctx), documentsOnly: os.Getenv("LARK_MCP_DOCS_ONLY") == "1"}
	defer a.jobs.close()
	if path := os.Getenv("LARK_MCP_SKILLS"); path != "" && !a.documentsOnly {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		a.skills, err = parseSkillPack(file, cliVersion)
		file.Close()
		if err != nil {
			return fmt.Errorf("load upstream Lark CLI skills: %w", err)
		}
	}
	if !a.documentsOnly {
		if path := os.Getenv("LARK_MCP_CATALOG"); path != "" {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			a.commands, err = parseCommandCatalog(file, cliVersion, cliRevision)
			file.Close()
			if err != nil {
				return fmt.Errorf("load upstream Lark CLI command catalog: %w", err)
			}
		}
		domains, err := discoverCLI(ctx, a.bin)
		if err != nil {
			log.Print(err)
		}
		a.catalog.domains = domains
	}
	if len(args) == 1 {
		return runHTTP(ctx, a)
	}
	return a.serve(ctx, os.Stdin, os.Stdout)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
