package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	skillsExtension = "io.modelcontextprotocol/skills"
	guideName       = "lark_get_skill_guide"
	skillRoot       = "skill://lark-cli-mcp/"
	sharedSkill     = "lark-shared"
	maxSkillBytes   = 16 << 20
)

var (
	skillName   = regexp.MustCompile(`^lark-[a-z0-9-]+$`)
	skillPath   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)
	releaseHash = regexp.MustCompile(`^[a-f0-9]{40}$`)
)

type skillFile struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}
type skillEntry struct {
	URI         string      `json:"uri"`
	Frontmatter M           `json:"frontmatter"`
	Resources   []skillFile `json:"resources"`
}
type skillPack struct {
	entries []skillEntry
	index   map[string]skillEntry
	files   map[string][]byte
}

func parseSkillPack(in io.Reader, wantVersion string) (*skillPack, error) {
	const maxPack = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(in, maxPack+1))
	if err != nil || len(raw) > maxPack {
		return nil, errors.New("unreadable or oversized skill pack")
	}
	var bundle struct {
		Version  string
		Revision string
		Skills   []struct {
			Name        string
			Frontmatter M
			Files       map[string][]byte
		}
	}
	if json.Unmarshal(raw, &bundle) != nil || (wantVersion != "" && wantVersion != bundle.Version) || !releaseHash.MatchString(bundle.Revision) || len(bundle.Skills) == 0 {
		return nil, errors.New("invalid source revision or CLI version of skill pack")
	}
	p := &skillPack{index: make(map[string]skillEntry), files: make(map[string][]byte)}
	for _, s := range bundle.Skills {
		d, ok := s.Frontmatter["description"].(string)
		if !skillName.MatchString(s.Name) || s.Frontmatter["name"] != s.Name || !ok || strings.TrimSpace(d) == "" ||
			len(s.Files["SKILL.md"]) == 0 || len(s.Files) > 512 {
			return nil, errors.New("invalid official skill entry")
		}
		root := skillRoot + s.Name + "/"
		entry := skillEntry{URI: root + "SKILL.md", Frontmatter: s.Frontmatter}
		if _, exists := p.index[entry.URI]; exists {
			return nil, errors.New("duplicate official skill")
		}
		paths := make([]string, 0, len(s.Files))
		for name := range s.Files {
			paths = append(paths, name)
		}
		sort.Strings(paths)
		total := 0
		for _, name := range paths {
			b := s.Files[name]
			total += len(b)
			if !skillPath.MatchString(name) || path.Clean(name) != name || total > maxSkillBytes {
				return nil, errors.New("invalid path or oversized official skill")
			}
			uri := root + name
			entry.Resources = append(entry.Resources, skillFile{uri, fmt.Sprintf("sha256:%x", sha256.Sum256(b)), len(b)})
			p.files[uri] = b
		}
		p.entries = append(p.entries, entry)
		p.index[entry.URI] = entry
	}
	sort.Slice(p.entries, func(i, j int) bool { return p.entries[i].URI < p.entries[j].URI })
	for _, name := range []string{sharedSkill, "lark-doc"} {
		if _, ok := p.index[skillRoot+name+"/SKILL.md"]; !ok {
			return nil, fmt.Errorf("required upstream skill is missing: %s", name)
		}
	}
	return p, nil
}

func (p *skillPack) rpc(r request) (any, int, string) {
	if p == nil {
		return nil, -32601, "method not found"
	}
	var params struct{ URI, Cursor string }
	if len(r.Params) != 0 && json.Unmarshal(r.Params, &params) != nil {
		return nil, -32602, "invalid skill or resource params"
	}
	if params.Cursor != "" {
		return nil, -32602, "invalid cursor"
	}
	switch r.Method {
	case "skills/list":
		return M{"skills": p.entries, "resultType": "complete"}, 0, ""
	case "skills/get":
		if entry, ok := p.index[params.URI]; ok {
			return M{"skill": entry, "resultType": "complete"}, 0, ""
		}
	case "resources/list":
		resources := make([]M, 0, len(p.files))
		for _, entry := range p.entries {
			for _, f := range entry.Resources {
				resource := M{"uri": f.URI, "name": path.Base(f.URI), "mimeType": resourceMime(f.URI)}
				if f.URI == entry.URI {
					resource["name"] = entry.Frontmatter["name"]
					resource["description"] = entry.Frontmatter["description"]
				}
				resources = append(resources, resource)
			}
		}
		return M{"resources": resources}, 0, ""
	case "resources/templates/list":
		return M{"resourceTemplates": []M{}}, 0, ""
	case "resources/read":
		if b, ok := p.files[params.URI]; ok {
			content := M{"uri": params.URI, "mimeType": resourceMime(params.URI)}
			if utf8.Valid(b) {
				content["text"] = string(b)
			} else {
				content["blob"] = b // encoding/json encodes []byte as Base64.
			}
			return M{"contents": []M{content}}, 0, ""
		}
	}
	return nil, -32602, "unknown bundled skill or resource URI"
}

func resourceMime(uri string) string {
	switch path.Ext(uri) {
	case ".md":
		return "text/markdown"
	case ".py", ".txt":
		return "text/plain"
	default:
		return "application/octet-stream"
	}
}

func (p *skillPack) guideTool() M {
	names := []string{}
	for _, entry := range p.entries {
		names = append(names, entry.Frontmatter["name"].(string))
	}
	return M{"name": guideName,
		"description": "CALL THIS FIRST if you have not loaded the relevant guide through MCP Skills. Pass the skill named in the command description. Omit skill to list the guides, omit file to read SKILL.md, or pass file to read a relevant reference. This tool reads the published skill bundle.",
		"inputSchema": M{"type": "object", "additionalProperties": false, "properties": M{
			"skill": M{"type": "string", "enum": names, "description": "Official skill name; omit to list bundled skill names."},
			"file":  M{"type": "string", "maxLength": 512, "description": "Exact bundled relative path. Default: SKILL.md."}}},
		"annotations": M{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}}
}

func (p *skillPack) guide(args M) M {
	for k := range args {
		if k != "skill" && k != "file" {
			return toolResult("unknown guide argument", true)
		}
	}
	if len(args) == 0 {
		var titles []string
		for _, e := range p.entries {
			titles = append(titles, fmt.Sprintf("%s — %s", e.Frontmatter["name"], e.Frontmatter["description"]))
		}
		return toolResult(strings.Join(titles, "\n"), false)
	}
	name, ok := args["skill"].(string)
	if !ok || !skillName.MatchString(name) {
		return toolResult("skill must be a bundled skill name", true)
	}
	file := "SKILL.md"
	if v, exists := args["file"]; exists {
		file, ok = v.(string)
		if !ok || len(file) > 512 || !skillPath.MatchString(file) || path.Clean(file) != file {
			return toolResult("file must be an exact bundled relative path", true)
		}
	}
	b, ok := p.files[skillRoot+name+"/"+file]
	if !ok || !utf8.Valid(b) || len(b) > 256<<10 {
		return toolResult("unknown, oversized or non-text skill file; use resources/read for binary files", true)
	}
	return toolResult(string(b), false)
}

func (p *skillPack) guideHint(tool string) string {
	if p == nil {
		return ""
	}
	skill := sharedSkill
	switch tool {
	case createTool, searchTool, fetchTool, updateTool, deleteTool, historyTool, cliDomainPrefix + "docs":
		skill = "lark-doc"
	case cliDomainPrefix + "api", cliDomainPrefix + "schema", cliSchemaGetTool, cliSchemaListTool:
		skill = "lark-openapi-explorer"
	default:
		if domain, ok := strings.CutPrefix(tool, cliDomainPrefix); ok {
			skill = "lark-" + domain
		}
	}
	if _, ok := p.index[skillRoot+skill+"/SKILL.md"]; !ok {
		skill = sharedSkill
	}
	return fmt.Sprintf("Before use, load the official skill %s%s/SKILL.md via MCP Skills, or first call %s with skill=%q.", skillRoot, skill, guideName, skill)
}

func (p *skillPack) guideDescriptions(tools []M) []M {
	out := make([]M, 0, len(tools)+1)
	for _, tool := range tools {
		entry := maps.Clone(tool)
		name, _ := entry["name"].(string)
		desc, _ := entry["description"].(string)
		schema, _ := entry["inputSchema"].(M)
		properties, _ := schema["properties"].(M)
		parameters := make(map[string]bool, len(properties))
		for name := range properties {
			parameters[name] = true
		}
		entry["description"] = compactDescription(desc, parameters, p.guideHint(name))
		out = append(out, entry)
	}
	if p != nil {
		out = append(out, p.guideTool())
	}
	return out
}
