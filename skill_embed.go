package main

// skill_embed.go — compile-time embedding of Agent Skills (skills/) backed by
// github.com/ghchinoy/mcpkit/skills for MCP SEP-2640 (io.modelcontextprotocol/skills).
//
// One embedded filesystem and one loaded *mcpskills.Registry feed four surfaces:
//   1. MCP SEP-2640 skills/list, skills/get, resources/directory/read, and skill:// resources/read
//   2. Backwards-compatible MCP prompts/get wrappers (main.go)
//   3. A2A Gemini/local LLM system instructions (a2a.go)
//   4. Agent Plugin v1.0.0 packaging (plugin.json + skills/)
//
// The //go:embed directive cannot use ".." so the embed lives in package main
// where skills/ is directly reachable.

import (
	"embed"
	"log"
	"sync"

	mcpskills "github.com/ghchinoy/mcpkit/skills"
)

//go:embed skills
var skillsFS embed.FS

var (
	skillRegistryOnce sync.Once
	skillRegistryInst *mcpskills.Registry
	skillRegistryErr  error
)

func eldamoSkillOptions() *mcpskills.Options {
	return &mcpskills.Options{
		Root:          "skills",
		DirectoryRead: true,
		CacheTTLMs:    eldamoResourceCacheTTLMs,
		CacheScope:    "public",
	}
}

func loadEldamoSkillRegistry() (*mcpskills.Registry, error) {
	skillRegistryOnce.Do(func() {
		skillRegistryInst, skillRegistryErr = mcpskills.Load(skillsFS, eldamoSkillOptions())
		if skillRegistryErr != nil {
			log.Printf("[MCP] Failed to load embedded Agent Skills registry: %v", skillRegistryErr)
		}
	})
	return skillRegistryInst, skillRegistryErr
}

func eldamoSkillRegistry() *mcpskills.Registry {
	reg, _ := loadEldamoSkillRegistry()
	return reg
}

// skillMarkdown returns the raw SKILL.md markdown for a named embedded skill,
// allowing legacy MCP prompt wrappers and A2A LLM system instructions to share
// the exact same source of truth as SEP-2640.
func skillMarkdown(name string) string {
	reg := eldamoSkillRegistry()
	if reg == nil {
		return ""
	}
	content, ok := reg.SkillContent(name)
	if !ok {
		return ""
	}
	return string(content)
}
