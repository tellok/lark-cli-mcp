package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	commandCatalogTool = "lark_cli_catalog"
	maxCatalogBytes    = 32 << 20
)

type commandCatalog struct {
	Version     string           `json:"version"`
	Revision    string           `json:"revision"`
	PathsSHA256 string           `json:"paths_sha256"`
	Commands    []catalogCommand `json:"commands"`
}

type catalogCommand struct {
	Path          string          `json:"path"`
	Use           string          `json:"use"`
	Short         string          `json:"short,omitempty"`
	Example       string          `json:"example,omitempty"`
	Source        string          `json:"source"`
	Risk          string          `json:"risk,omitempty"`
	Hidden        bool            `json:"hidden,omitempty"`
	Runnable      bool            `json:"runnable"`
	Flags         []M             `json:"flags,omitempty"`
	Identities    []string        `json:"identities,omitempty"`
	DefaultFields []string        `json:"default_fields,omitempty"`
	Schema        json.RawMessage `json:"schema,omitempty"`
	Help          string          `json:"help,omitempty"`
}

func parseCommandCatalog(r io.Reader, version, revision string) (*commandCatalog, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxCatalogBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCatalogBytes {
		return nil, errors.New("catalog exceeds the size limit")
	}
	var catalog commandCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, err
	}
	if catalog.Version == "" || (version != "" && catalog.Version != version) ||
		len(catalog.Revision) != 40 || (revision != "" && catalog.Revision != revision) {
		return nil, errors.New("catalog CLI version or revision does not match the adapter")
	}
	paths := sha256.New()
	var previous string
	for _, command := range catalog.Commands {
		if command.Path <= previous || command.Path != strings.Join(strings.Fields(command.Path), " ") {
			return nil, fmt.Errorf("invalid, duplicate, or unsorted command path %q", command.Path)
		}
		previous = command.Path
		_, _ = io.WriteString(paths, command.Path+"\n")
	}
	if len(catalog.Commands) == 0 || hex.EncodeToString(paths.Sum(nil)) != catalog.PathsSHA256 {
		return nil, errors.New("catalog command path checksum does not match")
	}
	return &catalog, nil
}

func commandCatalogDefinition() M {
	return M{
		"name":        commandCatalogTool,
		"description": "Search the complete official Lark CLI command catalog, including shortcuts and built-ins. Pass an exact command path for flags and any official input and output schema. Use lark_cli_call with the native argv to run it.",
		"inputSchema": M{"type": "object", "additionalProperties": false, "properties": M{
			"query":   textField("Search command paths and descriptions by keyword.", 256),
			"command": M{"type": "array", "minItems": 1, "maxItems": 8, "items": textField("One exact path segment, for example +history-list.", 128)},
			"cursor":  M{"type": "integer", "minimum": 0},
			"limit":   M{"type": "integer", "minimum": 1, "maximum": 100},
		}},
		"annotations": M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true},
	}
}

func (a *adapter) queryCommandCatalog(raw json.RawMessage) M {
	var args struct {
		Command       []string
		Query         string
		Cursor, Limit int
	}
	if decodeArgs(raw, &args) != nil || len(args.Command) > 8 || len(args.Query) > 256 ||
		args.Cursor < 0 || args.Limit < 0 || args.Limit > 100 {
		return toolResult("invalid catalog query or pagination parameters", true)
	}
	catalog := a.commands
	result := M{"version": catalog.Version, "revision": catalog.Revision}
	if len(args.Command) > 0 {
		for _, part := range args.Command {
			if part == "" || len(part) > 128 || strings.ContainsAny(part, " \t\r\n\x00") {
				return toolResult("command must contain individual native command names", true)
			}
		}
		path := strings.Join(args.Command, " ")
		index := sort.Search(len(catalog.Commands), func(i int) bool { return catalog.Commands[i].Path >= path })
		if index == len(catalog.Commands) || catalog.Commands[index].Path != path {
			return toolResult("command path not found in the official CLI catalog", true)
		}
		entry := catalog.Commands[index]
		result["command"] = args.Command
		result["description"] = entry.description(a.skills)
		result["metadata"] = entry
		return structuredToolResult(result, false)
	}

	if args.Limit == 0 {
		args.Limit = 25
	}
	terms := strings.Fields(strings.ToLower(args.Query))
	matches := make([]catalogCommand, 0)
	for _, entry := range catalog.Commands {
		if entry.matches(terms) {
			matches = append(matches, entry)
		}
	}
	start := min(args.Cursor, len(matches))
	end := min(start+args.Limit, len(matches))
	page := make([]M, 0, end-start)
	for _, entry := range matches[start:end] {
		page = append(page, M{
			"command": strings.Fields(entry.Path), "description": entry.description(a.skills),
			"source": entry.Source, "risk": entry.Risk, "runnable": entry.Runnable,
			"hidden": entry.Hidden, "has_schema": len(entry.Schema) > 0,
		})
	}
	result["commands"] = page
	result["total"] = len(matches)
	if end < len(matches) {
		result["next_cursor"] = end
	}
	return structuredToolResult(result, false)
}

func (c catalogCommand) matches(terms []string) bool {
	text := strings.ToLower(c.Path + " " + c.Short)
	for _, term := range terms {
		if !strings.Contains(text, term) {
			return false
		}
	}
	return true
}

func (c catalogCommand) description(skills *skillPack) string {
	var method cliMethodDescription
	if len(c.Schema) > 0 && json.Unmarshal(c.Schema, &method) == nil && method.Description != "" {
		return method.compact(skills)
	}
	names := make(map[string]bool, len(c.Flags)*2)
	for _, flag := range c.Flags {
		if name, ok := flag["name"].(string); ok {
			names[name] = true
			names["--"+name] = true
		}
	}
	domain, _, _ := strings.Cut(c.Path, " ")
	return compactDescription(c.Short, names, skills.guideHint(cliDomainPrefix+domain))
}
