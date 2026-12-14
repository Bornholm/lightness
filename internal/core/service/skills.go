package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// Skill sources. The source is part of the identifier, so a skill of a
// workspace can never take the place of an administered one.
const (
	SkillSourceWorkspace = "workspace"
	SkillSourceAdmin     = "admin"
)

const (
	maxInstructionBytes = 32 << 10
	maxSkillBytes       = 64 << 10
	instructionsPath    = "AGENTS.md"
)

// SkillEntry is a skill as the catalog lists it.
type SkillEntry struct {
	// ID is qualified: "workspace:name" or "admin:key@version".
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	// Version is set for administered skills.
	Version int `json:"version,omitempty"`
}

// Skills reads instructions and skills. They are text for the model: nothing
// here grants a tool, enables an extension or changes a policy.
type Skills struct {
	Store      port.ConversationStore
	Workspaces *Workspaces

	// descriptions caches the description of workspace skills by the
	// digest of their file, which never changes for a given content.
	mu           sync.Mutex
	descriptions map[string]string
}

// workspaceSkillName returns the name of the skill a manifest path
// declares, if it is one: skills/<name>/SKILL.md.
func workspaceSkillName(p string) (string, bool) {
	parts := strings.Split(p, "/")
	if len(parts) != 3 || parts[0] != "skills" || parts[2] != "SKILL.md" || parts[1] == "" {
		return "", false
	}

	return parts[1], true
}

// frontDescription extracts the description of a skill file: the
// "description:" line of its front matter, or its first line of text.
func frontDescription(content string) string {
	lines := strings.Split(content, "\n")

	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for _, line := range lines[1:] {
			line = strings.TrimSpace(line)
			if line == "---" {
				break
			}

			if value, ok := strings.CutPrefix(line, "description:"); ok {
				return clip(strings.Trim(strings.TrimSpace(value), `"'`), 300)
			}
		}
	}

	inFront := len(lines) > 0 && strings.TrimSpace(lines[0]) == "---"

	for i, line := range lines {
		line = strings.TrimSpace(line)

		if inFront {
			if i > 0 && line == "---" {
				inFront = false
			}

			continue
		}

		if line != "" {
			return clip(strings.TrimLeft(line, "# "), 300)
		}
	}

	return ""
}

func clip(text string, max int) string {
	if len(text) <= max {
		return text
	}

	return strings.ToValidUTF8(text[:max], "") + "…"
}

// Catalog lists the skills available in a workspace, with their source.
func (s *Skills) Catalog(ctx context.Context, workspace *model.Workspace, manifest model.Manifest) ([]SkillEntry, error) {
	var entries []SkillEntry

	for _, p := range SortedPaths(manifest) {
		name, ok := workspaceSkillName(p)
		if !ok || manifest[p].Dir {
			continue
		}

		description, err := s.describe(ctx, workspace, manifest, p)
		if err != nil {
			return nil, err
		}

		entries = append(entries, SkillEntry{ID: SkillSourceWorkspace + ":" + name, Name: name, Description: description, Source: SkillSourceWorkspace})
	}

	administered, err := s.enabled(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	sort.Slice(administered, func(i, j int) bool { return administered[i].Key < administered[j].Key })

	for _, skill := range administered {
		entries = append(entries, SkillEntry{
			ID:          fmt.Sprintf("%s:%s@%d", SkillSourceAdmin, skill.Key, skill.Version),
			Name:        skill.Name,
			Description: skill.Description,
			Source:      SkillSourceAdmin,
			Version:     skill.Version,
		})
	}

	return entries, nil
}

func (s *Skills) describe(ctx context.Context, workspace *model.Workspace, manifest model.Manifest, p string) (string, error) {
	sha := manifest[p].SHA256

	s.mu.Lock()
	cached, ok := s.descriptions[sha]
	s.mu.Unlock()

	if ok {
		return cached, nil
	}

	content, err := s.Workspaces.ReadPublished(ctx, workspace, manifest, p, 8<<10)
	if err != nil {
		return "", err
	}

	description := frontDescription(content)

	s.mu.Lock()
	if s.descriptions == nil || len(s.descriptions) > 4096 {
		s.descriptions = map[string]string{}
	}
	s.descriptions[sha] = description
	s.mu.Unlock()

	return description, nil
}

// Instructions returns the AGENTS.md of the workspace, or "".
func (s *Skills) Instructions(ctx context.Context, workspace *model.Workspace, manifest model.Manifest) (string, error) {
	content, err := s.Workspaces.ReadPublished(ctx, workspace, manifest, instructionsPath, maxInstructionBytes)
	if errors.Is(err, port.ErrNotFound) {
		return "", nil
	}

	return content, err
}

// Load returns the content of a skill by its qualified identifier.
func (s *Skills) Load(ctx context.Context, workspace *model.Workspace, manifest model.Manifest, id string) (string, error) {
	source, rest, ok := strings.Cut(id, ":")
	if !ok {
		return "", errors.Wrapf(port.ErrNotFound, "skill %q: the identifier must name its source", id)
	}

	switch source {
	case SkillSourceWorkspace:
		if strings.ContainsAny(rest, "/\\") || rest == "" {
			return "", errors.Wrapf(port.ErrNotFound, "skill %q", id)
		}

		return s.Workspaces.ReadPublished(ctx, workspace, manifest, "skills/"+rest+"/SKILL.md", maxSkillBytes)
	case SkillSourceAdmin:
		key, rawVersion, versioned := strings.Cut(rest, "@")

		var (
			skill *model.Skill
			err   error
		)

		if versioned {
			version, convErr := strconv.Atoi(rawVersion)
			if convErr != nil {
				return "", errors.Wrapf(port.ErrNotFound, "skill %q", id)
			}

			// A skill that is turned off is not loaded by a version
			// either: its identifier is easy to guess.
			var disabled map[string]bool

			if disabled, err = s.Store.DefinitionsDisabled(ctx, model.DefinitionSkill); err == nil && disabled[key] {
				err = errors.Wrapf(port.ErrNotFound, "skill %q", id)
			}

			if err == nil {
				skill, err = s.Store.GetSkill(ctx, key, version)
			}
		} else {
			skill, err = s.latest(ctx, key)
		}

		if err != nil {
			return "", errors.WithStack(err)
		}

		return skill.Content, nil
	default:
		return "", errors.Wrapf(port.ErrNotFound, "skill %q: unknown source", id)
	}
}

// enabled returns the latest version of the administered skills, without
// those of the directory of definitions nobody turned on.
func (s *Skills) enabled(ctx context.Context) ([]model.Skill, error) {
	skills, err := s.Store.ListSkills(ctx)
	if err != nil {
		return nil, err
	}

	disabled, err := s.Store.DefinitionsDisabled(ctx, model.DefinitionSkill)
	if err != nil {
		return nil, err
	}

	kept := skills[:0]

	for _, skill := range skills {
		if !disabled[skill.Key] {
			kept = append(kept, skill)
		}
	}

	return kept, nil
}

func (s *Skills) latest(ctx context.Context, key string) (*model.Skill, error) {
	skills, err := s.enabled(ctx)
	if err != nil {
		return nil, err
	}

	for i := range skills {
		if skills[i].Key == key {
			return &skills[i], nil
		}
	}

	return nil, port.ErrNotFound
}

// LoadSkillTool is the kernel tool that loads a skill on demand.
type LoadSkillTool struct {
	Skills *Skills
}

func (LoadSkillTool) Spec() chat.ToolSpec {
	return chat.ToolSpec{
		Name:        "load_skill",
		Description: "Load the full content of a skill listed in the skill catalog, by its qualified identifier.",
		Parameters:  object(map[string]any{"id": str(`Qualified identifier, as listed: "workspace:name" or "admin:key@version".`)}, "id"),
	}
}

func (t LoadSkillTool) Invoke(ctx context.Context, invocation ToolInvocation) (ToolResult, error) {
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(invocation.Call.Arguments), &args); err != nil || args.ID == "" {
		return ToolResult{Content: "load_skill: the id argument is required.", Status: model.ToolError}, nil
	}

	content, err := t.Skills.Load(ctx, invocation.Workspace, invocation.Manifest, args.ID)
	if errors.Is(err, port.ErrNotFound) {
		return ToolResult{Content: "load_skill: no skill with the identifier " + args.ID + ". Use an identifier of the catalog.", Status: model.ToolError}, nil
	}
	if err != nil {
		return ToolResult{}, err
	}

	return ToolResult{Content: content, Status: model.ToolOK}, nil
}

var _ ServerTool = LoadSkillTool{}
