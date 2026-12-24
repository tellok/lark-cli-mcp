package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	cliCallTool       = "lark_cli_call"
	cliHelpTool       = "lark_cli_help"
	cliSchemaListTool = "lark_cli_schema_list"
	cliSchemaGetTool  = "lark_cli_schema_get"
	cliDomainPrefix   = "lark_cmd_"
	cliJobPollTool    = "lark_cli_job_poll"
	cliJobCancelTool  = "lark_cli_job_cancel"
	maxOutput         = 2 << 20
	maxSchemaOutput   = 16 << 20
)

var (
	cliDomainName  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	cliHelpSegment = regexp.MustCompile(`^\+?[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	cliMethod      = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+){2,}$`)
)

type cliDomain struct {
	name        string
	description string
}

type cliMethodSummary struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Description string `json:"description"`
}

type cliCatalog struct {
	domains []cliDomain

	mu      sync.Mutex
	methods []cliMethodSummary
}

func discoverCLI(ctx context.Context, bin string) ([]cliDomain, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output := runCLI(ctx, bin, []string{"__complete", ""}, "", "", maxOutput)
	if output.err != nil || output.stdout.overflow {
		return nil, errors.New("could not discover the official CLI command groups")
	}
	var groups []cliDomain
	seen := map[string]bool{}
	for line := range strings.SplitSeq(output.stdout.String(), "\n") {
		name, description, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if !cliDomainName.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		groups = append(groups, cliDomain{name, description})
	}
	if len(groups) == 0 {
		return nil, errors.New("the official CLI did not report any command groups")
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].name < groups[j].name })
	return groups, nil
}

func (a *adapter) cliTools() []M {
	arguments := func(required bool) M {
		argv := M{"type": "array", "items": textField("One native CLI argument.", 256<<10), "maxItems": 256}
		schema := M{"type": "object", "additionalProperties": false, "properties": M{
			"argv": argv, "stdin": textField("UTF-8 data for the command's stdin.", 256<<10),
			"timeout_seconds": M{"type": "integer", "minimum": 0, "maximum": 86400,
				"description": "Foreground 1–45 seconds (default 40), or background up to 86400 seconds (default 300). Use 0 in the background to run until canceled."},
			"background": M{"type": "boolean", "description": "Return a job ID immediately. Use lark_cli_job_poll for output."},
			"files": M{"type": "object", "maxProperties": 32,
				"description":          "Relative paths and base64 file contents. File transfer uses a temporary command directory.",
				"additionalProperties": M{"type": "string", "contentEncoding": "base64"}},
			"read_files": M{"type": "array", "maxItems": 32, "items": textField("Relative output file path to return as base64.", 240)},
		}}
		if required {
			argv["minItems"] = 1
			schema["required"] = []string{"argv"}
		}
		return schema
	}
	readOnly := M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true}
	cliAnnotations := M{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true}
	jobID := textField("Job ID returned by a background command.", 32)
	cursor := M{"type": "integer", "minimum": 0, "description": "Byte offset returned by the previous poll."}
	tools := []M{
		{"name": cliHelpTool, "description": "Read the upstream Lark CLI help and a short description for a command path. Omit command to discover all root commands.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "properties": M{
				"command": M{"type": "array", "items": textField("One command or subcommand name.", 128), "maxItems": 8},
			}}, "annotations": readOnly},
		{"name": cliSchemaListTool, "description": "Discover typed API methods from the bundled CLI schema, filtered and paginated on demand.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "properties": M{
				"prefix": textField("Command group or method prefix, for example calendar or calendar.events.", 128),
				"cursor": M{"type": "integer", "minimum": 0},
				"limit":  M{"type": "integer", "minimum": 1, "maximum": 100},
			}}, "annotations": readOnly},
		{"name": cliSchemaGetTool, "description": "Read one typed API method's input schema, output schema, scopes and short description. Use raw for the original CLI schema.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"method"}, "properties": M{
				"method": textField("Dotted method name, for example calendar.events.get.", 256),
				"raw":    M{"type": "boolean", "description": "Return the original official CLI schema output."},
			}}, "annotations": readOnly},
		{"name": cliCallTool, "description": "Run any official Lark CLI command with its native argument array. Read lark_cli_help or lark_cli_schema_get for exact flags. Use a relevant lark_cmd_* tool when available.",
			"inputSchema": arguments(true), "annotations": cliAnnotations},
		{"name": cliJobPollTool, "description": "Poll a background Lark CLI command for incremental stdout and stderr, exit status and requested output files.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"job_id"}, "properties": M{
				"job_id": jobID, "stdout_cursor": cursor, "stderr_cursor": cursor,
			}}, "annotations": readOnly},
		{"name": cliJobCancelTool, "description": "Cancel a previously started background Lark CLI command by its job ID.",
			"inputSchema": M{"type": "object", "additionalProperties": false, "required": []string{"job_id"},
				"properties": M{"job_id": jobID}}, "annotations": M{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true}},
	}
	for _, domain := range a.catalog.domains {
		description := fmt.Sprintf("Run lark-cli %s with its native arguments. %s Read lark_cli_help for subcommands and flags.", domain.name, domain.description)
		tools = append(tools, M{"name": cliDomainPrefix + domain.name, "description": description, "inputSchema": arguments(false), "annotations": cliAnnotations})
	}
	if a.commands != nil {
		tools = append(tools, commandCatalogDefinition())
	}
	return tools
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func (a *adapter) callCLITool(ctx context.Context, name string, raw json.RawMessage) (M, bool) {
	switch name {
	case commandCatalogTool:
		if a.commands != nil {
			return a.queryCommandCatalog(raw), true
		}
		return nil, false
	case cliHelpTool:
		var args struct{ Command []string }
		if decodeArgs(raw, &args) != nil || len(args.Command) > 8 {
			return toolResult("invalid command path", true), true
		}
		for _, part := range args.Command {
			if len(part) > 128 || !cliHelpSegment.MatchString(part) {
				return toolResult("command must contain only command names", true), true
			}
		}
		return a.cliHelpResult(args.Command, a.runCLIInspection(ctx, append(args.Command, "--help"))), true
	case cliSchemaListTool:
		return a.listCLISchemas(ctx, raw), true
	case cliSchemaGetTool:
		var args struct {
			Method string
			Raw    bool
		}
		if decodeArgs(raw, &args) != nil || len(args.Method) > 256 || !cliMethod.MatchString(args.Method) {
			return toolResult("method must be a dotted upstream API method name", true), true
		}
		out := a.runCLIInspection(ctx, []string{"schema", args.Method})
		if !args.Raw {
			out = a.describeCLISchema(out)
		}
		return cliSummary(out, nil, nil), true
	case cliCallTool:
		return a.callNativeCLI(ctx, "", raw), true
	case cliJobPollTool, cliJobCancelTool:
		return a.callCLIJobTool(name, raw), true
	}
	if group, ok := strings.CutPrefix(name, cliDomainPrefix); ok {
		for _, domain := range a.catalog.domains {
			if group == domain.name {
				return a.callNativeCLI(ctx, group, raw), true
			}
		}
	}
	return nil, false
}

func (a *adapter) runCLIInspection(ctx context.Context, argv []string) cliOutput {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return runCLI(ctx, a.bin, argv, "", "", maxOutput)
}

func (a *adapter) listCLISchemas(ctx context.Context, raw json.RawMessage) M {
	var args struct {
		Prefix        string
		Cursor, Limit int
	}
	if decodeArgs(raw, &args) != nil || args.Cursor < 0 || args.Limit < 0 || args.Limit > 100 || len(args.Prefix) > 128 {
		return toolResult("invalid schema filter or pagination parameters", true)
	}
	if args.Limit == 0 {
		args.Limit = 25
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	a.catalog.mu.Lock()
	defer a.catalog.mu.Unlock()
	if a.catalog.methods == nil {
		result := runCLI(ctx, a.bin, []string{"schema"}, "", "", maxSchemaOutput)
		var upstream []cliMethodDescription
		if result.err != nil || result.stdout.overflow || json.Unmarshal(result.stdout.Bytes(), &upstream) != nil || len(upstream) == 0 {
			return toolResult("could not read the official CLI schema. Use lark_cli_help to inspect command groups.", true)
		}
		methods := make([]cliMethodSummary, 0, len(upstream))
		for _, method := range upstream {
			methods = append(methods, cliMethodSummary{
				Name: method.Name, Method: strings.Join(strings.Fields(method.Name), "."), Description: method.compact(a.skills),
			})
		}
		sort.Slice(methods, func(i, j int) bool { return methods[i].Name < methods[j].Name })
		a.catalog.methods = methods
	}
	prefix := strings.Join(strings.Fields(strings.ToLower(args.Prefix)), ".")
	matching := make([]cliMethodSummary, 0)
	for _, method := range a.catalog.methods {
		if strings.HasPrefix(strings.ToLower(method.Method), prefix) {
			matching = append(matching, method)
		}
	}
	start := min(args.Cursor, len(matching))
	end := min(start+args.Limit, len(matching))
	result := M{"methods": matching[start:end], "total": len(matching)}
	if end < len(matching) {
		result["next_cursor"] = end
	}
	return structuredToolResult(result, false)
}

type cliArgs struct {
	Argv           []string          `json:"argv"`
	Stdin          string            `json:"stdin"`
	TimeoutSeconds *int              `json:"timeout_seconds"`
	Background     bool              `json:"background"`
	Files          map[string][]byte `json:"files"`
	ReadFiles      []string          `json:"read_files"`
}

func (args cliArgs) timeout() (time.Duration, error) {
	seconds, maxSeconds := 40, 45
	if args.Background {
		seconds, maxSeconds = 300, 86400
	}
	if args.TimeoutSeconds != nil {
		seconds = *args.TimeoutSeconds
	}
	if seconds < 0 || seconds > maxSeconds || (seconds == 0 && !args.Background) {
		return 0, errors.New("timeout_seconds is out of range for the selected execution mode")
	}
	return time.Duration(seconds) * time.Second, nil
}

func (a *adapter) callNativeCLI(ctx context.Context, domain string, raw json.RawMessage) M {
	var args cliArgs
	if decodeArgs(raw, &args) != nil {
		return toolResult("invalid CLI arguments", true)
	}
	if (domain == "" && len(args.Argv) == 0) || len(args.Argv) > 256 || len(args.Stdin) > 256<<10 {
		return toolResult("expected native CLI argv and optional stdin within the size limit", true)
	}
	for _, arg := range args.Argv {
		if strings.ContainsRune(arg, 0) || len(arg) > 256<<10 {
			return toolResult("invalid native CLI argument", true)
		}
	}
	if domain != "" {
		args.Argv = append([]string{domain}, args.Argv...)
	}
	duration, err := args.timeout()
	if err != nil {
		return toolResult(err.Error(), true)
	}
	work, err := prepareCLIFiles(args.Files, args.ReadFiles)
	if err != nil {
		return toolResult(err.Error(), true)
	}
	if args.Background {
		if a.jobs == nil {
			work.close()
			return toolResult("background commands are unavailable", true)
		}
		return a.jobs.start(a.bin, args, work, duration)
	}
	defer work.close()
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	output := runCLI(ctx, a.bin, args.Argv, args.Stdin, work.dir, maxOutput)
	files, fileErrors := work.collect(args.ReadFiles)
	return cliSummary(output, files, fileErrors)
}

type cliWorkDir struct {
	dir  string
	root *os.Root
}

func validCLIFile(name string) bool {
	return name != "." && len(name) <= 240 && !strings.ContainsRune(name, '\\') && fs.ValidPath(name)
}

func prepareCLIFiles(files map[string][]byte, outputs []string) (cliWorkDir, error) {
	if len(files) == 0 && len(outputs) == 0 {
		return cliWorkDir{}, nil
	}
	if len(files) > 32 || len(outputs) > 32 {
		return cliWorkDir{}, errors.New("expected at most 32 input and 32 output files")
	}
	total := 0
	for name, data := range files {
		total += len(data)
		if !validCLIFile(name) || total > 384<<10 {
			return cliWorkDir{}, errors.New("input files require safe relative paths and at most 384 KiB of decoded data")
		}
	}
	for _, name := range outputs {
		if !validCLIFile(name) {
			return cliWorkDir{}, errors.New("output files require safe relative paths")
		}
	}
	dir, err := os.MkdirTemp("", "lark-cli-mcp-")
	if err != nil {
		return cliWorkDir{}, errors.New("could not create a temporary CLI workspace")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = os.Remove(dir)
		return cliWorkDir{}, errors.New("could not open the temporary CLI workspace")
	}
	work := cliWorkDir{dir, root}
	for name, data := range files {
		if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
			if err := root.MkdirAll(name[:slash], 0700); err != nil {
				work.close()
				return cliWorkDir{}, fmt.Errorf("could not create input directory for %q", name)
			}
		}
		if err := root.WriteFile(name, data, 0600); err != nil {
			work.close()
			return cliWorkDir{}, fmt.Errorf("could not write input file %q", name)
		}
	}
	return work, nil
}

func (work cliWorkDir) collect(names []string) (map[string][]byte, []string) {
	if len(names) == 0 {
		return nil, nil
	}
	files := make(map[string][]byte)
	var failures []string
	remaining := 1 << 20
	for _, name := range names {
		data, err := readCLIFile(work.root, name, remaining)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", name, err))
			continue
		}
		files[name] = data
		remaining -= len(data)
	}
	return files, failures
}

func readCLIFile(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("could not access a regular output file in the workspace")
	}
	if info.Size() > int64(limit) {
		return nil, errors.New("output file limit exceeded")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, errors.New("could not open output file")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if len(data) > limit {
		return nil, errors.New("output file limit exceeded")
	}
	return data, err
}

func (work cliWorkDir) close() {
	if work.root != nil {
		_ = work.root.Close()
		_ = os.RemoveAll(work.dir)
	}
}

type cappedOutput struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedOutput) Write(value []byte) (int, error) {
	n := len(value)
	if remaining := b.limit - b.Len(); n > remaining {
		b.overflow = true
		value = value[:remaining]
	}
	b.Buffer.Write(value)
	return n, nil
}

type cliOutput struct {
	stdout, stderr cappedOutput
	exitCode       int
	err            error
	timedOut       bool
}

func cliProcess(ctx context.Context, bin string, argv []string, stdin, dir string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	setupCLICancel(cmd)
	return cmd
}

func runCLI(ctx context.Context, bin string, argv []string, stdin, dir string, outputLimit int) cliOutput {
	out := cliOutput{stdout: cappedOutput{limit: outputLimit}, stderr: cappedOutput{limit: outputLimit}}
	cmd := cliProcess(ctx, bin, argv, stdin, dir)
	cmd.Stdout = &out.stdout
	cmd.Stderr = &out.stderr
	out.err = cmd.Run()
	out.exitCode = cmd.ProcessState.ExitCode()
	out.timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
	return out
}

func addCLIStream(result M, name string, data []byte) {
	if utf8.Valid(data) {
		result[name] = string(data)
	} else {
		result[name+"_base64"] = data
	}
}

func cliResultFields(out cliOutput) M {
	result := M{"exit_code": out.exitCode, "timed_out": out.timedOut,
		"stdout_truncated": out.stdout.overflow, "stderr_truncated": out.stderr.overflow}
	addCLIStream(result, "stdout", out.stdout.Bytes())
	addCLIStream(result, "stderr", out.stderr.Bytes())
	if out.err != nil && out.exitCode < 0 {
		result["process_error"] = out.err.Error()
	}
	return result
}

func cliSummary(out cliOutput, files map[string][]byte, fileErrors []string) M {
	result := cliResultFields(out)
	if len(files) > 0 {
		result["files"] = files
	}
	if len(fileErrors) > 0 {
		result["file_errors"] = fileErrors
	}
	return structuredToolResult(result, out.err != nil || len(fileErrors) > 0)
}

func structuredToolResult(value M, isError bool) M {
	text, err := json.Marshal(value)
	if err != nil {
		return toolResult("could not encode the CLI result", true)
	}
	result := toolResult(string(text), isError)
	result["structuredContent"] = value
	return result
}
