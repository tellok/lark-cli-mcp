package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

const maxDescriptionRunes = 512

var (
	parameterRow = regexp.MustCompile("^(?:(?:[-*+•]|[0-9]+[.)])[ \t]+)?[*`]*([A-Za-z0-9_.-]+)[*`]*(?:[ \t]*\\([^)]*\\))?[ \t]*(?:[:：]|[–—-][ \t]+)")
	helpFlag     = regexp.MustCompile(`(?m)^[ \t]+(?:-[A-Za-z0-9], )?(--[A-Za-z0-9][A-Za-z0-9-]*)[ \t]`)
	flagClause   = regexp.MustCompile("^`?(--[A-Za-z0-9][A-Za-z0-9-]*)`?(?:$|[ \t=:：])")
)

// Compact the description presented to the agent. Standalone argument rows
// repeat the input schema. Mentions in prose can describe command behavior.
func compactDescription(description string, parameters map[string]bool, guide string) string {
	lines := make([]string, 0)
	var heading string
	for line := range strings.SplitSeq(description, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			heading = ""
			continue
		}
		switch strings.ToLower(strings.Trim(line, " #*`：:")) {
		case "parameters", "arguments", "flags", "参数", "参数说明":
			heading = line
			continue
		}
		if match := parameterRow.FindStringSubmatch(line); match != nil && parameters[match[1]] {
			continue
		}
		line = compactFlagClauses(line, parameters)
		if line == "" {
			continue
		}
		if heading != "" {
			lines = append(lines, heading)
			heading = ""
		}
		lines = append(lines, line)
	}
	body := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	if body == "" {
		return guide
	}
	budget := maxDescriptionRunes
	if guide != "" {
		budget -= utf8.RuneCountInString(guide) + 2
	}
	if budget <= 1 {
		return guide
	}
	if runes := []rune(body); len(runes) > budget {
		body = strings.TrimSpace(string(runes[:budget-1])) + "…"
	}
	if guide != "" {
		return body + "\n\n" + guide
	}
	return body
}

// Native shortcut summaries also list flag details as semicolon-separated clauses.
func compactFlagClauses(line string, parameters map[string]bool) string {
	if len(parameters) == 0 || !strings.Contains(line, ";") {
		return line
	}
	clauses := strings.Split(line, ";")
	kept := clauses[:0]
	for _, clause := range clauses {
		clause = strings.TrimSpace(clause)
		if match := flagClause.FindStringSubmatch(clause); match != nil && parameters[match[1]] {
			continue
		}
		kept = append(kept, clause)
	}
	if len(kept) == len(clauses) {
		return line
	}
	return strings.Trim(strings.Join(kept, "; "), "; ")
}

type cliSchemaFields struct {
	Flag       string                     `json:"flag"`
	Properties map[string]cliSchemaFields `json:"properties"`
	Items      *cliSchemaFields           `json:"items"`
}

func (schema cliSchemaFields) addParameterNames(names map[string]bool, prefix string) {
	for name, field := range schema.Properties {
		names[name] = true
		names[prefix+name] = true
		if field.Flag != "" {
			names[field.Flag] = true
		}
		field.addParameterNames(names, prefix+name+".")
	}
	if schema.Items != nil {
		schema.Items.addParameterNames(names, prefix)
	}
}

type cliMethodDescription struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema cliSchemaFields `json:"inputSchema"`
}

func (m cliMethodDescription) compact(skills *skillPack) string {
	names := make(map[string]bool)
	m.InputSchema.addParameterNames(names, "")
	domain, _, _ := strings.Cut(m.Name, " ")
	return compactDescription(m.Description, names, skills.guideHint(cliDomainPrefix+domain))
}

func (a *adapter) describeCLISchema(out cliOutput) cliOutput {
	if out.err != nil || out.stdout.overflow {
		return out
	}
	var method cliMethodDescription
	var schema map[string]json.RawMessage
	original := out.stdout.Bytes()
	if json.Unmarshal(original, &method) != nil || method.Name == "" || json.Unmarshal(original, &schema) != nil {
		return out
	}
	schema["description"], _ = json.Marshal(method.compact(a.skills))
	encoded, err := json.Marshal(schema)
	if err == nil && len(encoded) < out.stdout.limit {
		out.stdout.Buffer = *bytes.NewBuffer(append(encoded, '\n'))
	}
	return out
}

func (a *adapter) cliHelpResult(command []string, out cliOutput) M {
	result := cliResultFields(out)
	if out.err == nil && !out.stdout.overflow {
		tool := cliHelpTool
		if len(command) > 0 {
			tool = cliDomainPrefix + command[0]
		}
		help := strings.TrimSpace(out.stdout.String())
		description, _, _ := strings.Cut(help, "\n\n")
		parameters := make(map[string]bool)
		for _, flag := range helpFlag.FindAllStringSubmatch(help, -1) {
			parameters[flag[1]] = true
		}
		result["description"] = compactDescription(description, parameters, a.skills.guideHint(tool))
	}
	return structuredToolResult(result, out.err != nil)
}
