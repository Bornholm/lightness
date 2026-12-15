package service

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pkg/errors"
	"go.yaml.in/yaml/v3"

	"github.com/bornholm/lightness/internal/core/model"
)

// Bounds of the commands of the conversation.
const (
	MaxCommandBytes = 16 << 10
	// maxWorkspaceCommands bounds the files commands/<name>.md read for a
	// session.
	maxWorkspaceCommands = 50
	// WorkspaceCommandsDir holds the commands of a workspace.
	WorkspaceCommandsDir = "commands"
)

// CommandName is the form of the name of a command, typed after "/".
var CommandName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// BuiltinCommands run in the page: no other command takes their names.
var BuiltinCommands = []string{"help", "compact", "reset"}

// Sources of a command of the conversation.
const (
	CommandSourceWorkspace  = "workspace"
	CommandSourceDefinition = "definition"
)

// CommandSpec is a command file once read.
type CommandSpec struct {
	Description  string
	ArgumentHint string
	Content      string
}

type commandHead struct {
	Description  string `yaml:"description"`
	ArgumentHint string `yaml:"argument-hint"`
}

// ParseCommand reads a command file: an optional YAML front matter with
// description and argument-hint, then the text sent to the agent. Without
// a description, the first line of the text stands for it.
func ParseCommand(data []byte) (CommandSpec, error) {
	if len(data) > MaxCommandBytes {
		return CommandSpec{}, errors.Errorf("le fichier dépasse %d octets", MaxCommandBytes)
	}

	if !utf8.Valid(data) {
		return CommandSpec{}, errors.New("ce n'est pas un fichier texte en UTF-8")
	}

	text := strings.ReplaceAll(string(data), "\r\n", "\n")

	var head commandHead

	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		raw, body, found := strings.Cut(rest, "\n---\n")
		if !found {
			if !strings.HasSuffix(rest, "\n---") {
				return CommandSpec{}, errors.New("l'en-tête YAML n'est pas fermé par une ligne « --- »")
			}

			raw, body = strings.TrimSuffix(rest, "\n---"), ""
		}

		decoder := yaml.NewDecoder(bytes.NewReader([]byte(raw)))
		decoder.KnownFields(true)

		if err := decoder.Decode(&head); err != nil && err.Error() != "EOF" {
			return CommandSpec{}, errors.Errorf("en-tête YAML illisible : %s", err)
		}

		text = body
	}

	spec := CommandSpec{
		Description:  strings.TrimSpace(head.Description),
		ArgumentHint: clip(strings.TrimSpace(head.ArgumentHint), 80),
		Content:      strings.TrimSpace(text),
	}

	if spec.Content == "" {
		return CommandSpec{}, errors.New("la commande n'a pas de texte")
	}

	if spec.Description == "" {
		first, _, _ := strings.Cut(spec.Content, "\n")
		spec.Description = strings.TrimSpace(strings.TrimLeft(first, "# "))
	}

	spec.Description = clip(spec.Description, 300)

	return spec, nil
}

// ExpandCommand returns the message a command becomes: its text with the
// arguments in place of $ARGUMENTS, or after it when it has no such place.
func ExpandCommand(content, args string) string {
	args = strings.TrimSpace(args)
	if strings.Contains(content, "$ARGUMENTS") {
		return strings.ReplaceAll(content, "$ARGUMENTS", args)
	}

	if args == "" {
		return content
	}

	return content + "\n\n" + args
}

// CommandEntry is a command of the conversation as a tab lists it.
type CommandEntry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint,omitempty"`
	Source      string `json:"source"`
	// content is the text the command becomes.
	content string
}

// chatCommands lists the commands of a workspace: its own files
// commands/<name>.md first, then those of the directory of definitions an
// administrator turned on. A name taken already is left out.
func (c *Conversations) chatCommands(ctx context.Context, workspace *model.Workspace, manifest model.Manifest) ([]CommandEntry, error) {
	taken := map[string]bool{}
	for _, name := range BuiltinCommands {
		taken[name] = true
	}

	var entries []CommandEntry

	paths := make([]string, 0)

	for p, entry := range manifest {
		name, ok := workspaceCommandName(p)
		if ok && !entry.Dir && entry.Size <= MaxCommandBytes {
			paths = append(paths, name)
		}
	}

	sort.Strings(paths)

	if len(paths) > maxWorkspaceCommands {
		paths = paths[:maxWorkspaceCommands]
	}

	for _, name := range paths {
		if taken[name] {
			continue
		}

		raw, err := c.Workspaces.ReadPublished(ctx, workspace, manifest, WorkspaceCommandsDir+"/"+name+".md", MaxCommandBytes)
		if err != nil {
			slog.WarnContext(ctx, "workspace command unreadable", slog.String("command", name), slog.String("error", err.Error()))

			continue
		}

		spec, err := ParseCommand([]byte(raw))
		if err != nil {
			continue
		}

		taken[name] = true
		entries = append(entries, CommandEntry{Name: name, Description: spec.Description, Hint: spec.ArgumentHint, Source: CommandSourceWorkspace, content: spec.Content})
	}

	commands, err := c.Store.ListChatCommands(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	disabled, err := c.Store.DefinitionsDisabled(ctx, model.DefinitionCommand)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, command := range commands {
		if disabled[command.Key] || taken[command.Key] {
			continue
		}

		taken[command.Key] = true
		entries = append(entries, CommandEntry{
			Name: command.Key, Description: command.Description, Hint: command.ArgumentHint,
			Source: CommandSourceDefinition, content: command.Content,
		})
	}

	return entries, nil
}

// Commands returns the commands of the conversation of a workspace that the
// server expands, for a tab that saw its files change.
func (c *Conversations) Commands(ctx context.Context, principal *Principal, workspaceID string) ([]CommandEntry, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	return c.chatCommands(ctx, workspace, manifest)
}

// workspaceCommandName returns the name of the command a manifest path
// declares, if it is one: commands/<name>.md.
func workspaceCommandName(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, WorkspaceCommandsDir+"/")
	if !ok {
		return "", false
	}

	name, ok := strings.CutSuffix(rest, ".md")
	if !ok || !CommandName.MatchString(name) {
		return "", false
	}

	return name, true
}

// expandCommand turns "/name arguments" into the message of the command.
func (c *Conversations) expandCommand(ctx context.Context, workspace *model.Workspace, typed string) (string, error) {
	typed = strings.TrimSpace(typed)

	rest, ok := strings.CutPrefix(typed, "/")
	if !ok {
		return "", errors.WithStack(&TurnError{Code: UnknownCommand, Message: "Une commande commence par « / »."})
	}

	name, args, _ := strings.Cut(rest, " ")
	if i := strings.IndexAny(name, "\t\n"); i >= 0 {
		name, args = name[:i], name[i:]+" "+args
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return "", err
	}

	entries, err := c.chatCommands(ctx, workspace, manifest)
	if err != nil {
		return "", err
	}

	for _, entry := range entries {
		if entry.Name == name {
			return ExpandCommand(entry.content, args), nil
		}
	}

	return "", errors.WithStack(&TurnError{Code: UnknownCommand, Message: "Commande inconnue : /" + name + "."})
}
