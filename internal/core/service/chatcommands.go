package service

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"go.yaml.in/yaml/v3"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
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
	CommandSourcePlugin     = "plugin"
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
	// Owner is the plugin of a command of a plugin.
	Owner string `json:"owner,omitempty"`
	// Sends is true when the command becomes a message to the agent;
	// false when its answer is shown to the user only.
	Sends bool `json:"sends"`
	// content is the text a template command becomes, and remote the tool
	// a command of a plugin runs.
	content string
	remote  *RemoteTool
}

// chatCommands lists the commands of a workspace: its own files
// commands/<name>.md first, then those of the directory of definitions an
// administrator turned on. A name taken already is left out.
func (c *Conversations) chatCommands(ctx context.Context, principal *Principal, workspace *model.Workspace, manifest model.Manifest) ([]CommandEntry, error) {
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
			slog.WarnContext(ctx, "workspace command invalid", slog.String("command", name), slog.String("error", err.Error()))

			continue
		}

		taken[name] = true
		entries = append(entries, CommandEntry{Name: name, Description: spec.Description, Hint: spec.ArgumentHint, Source: CommandSourceWorkspace, Sends: true, content: spec.Content})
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
			Source: CommandSourceDefinition, Sends: true, content: command.Content,
		})
	}

	extra, err := c.pluginCommands(ctx, principal, workspace, taken)
	if err != nil {
		return nil, err
	}

	return append(entries, extra...), nil
}

// pluginCommands lists the commands of the tools of the plugins the role may
// give the agent. A tool that acts outside the instance needs approved
// destinations, as for the agent; typing the command is the confirmation.
func (c *Conversations) pluginCommands(ctx context.Context, principal *Principal, workspace *model.Workspace, taken map[string]bool) ([]CommandEntry, error) {
	if c.Remote == nil {
		return nil, nil
	}

	restriction := Restriction(workspace)

	var entries []CommandEntry

	for _, tool := range c.Remote.Tools() {
		command := tool.Command
		if command == nil || taken[command.Name] || !CommandName.MatchString(command.Name) {
			continue
		}

		if !principal.Policies.Evaluate(model.ResourceServerToolAgent, tool.Name, restriction).Allowed {
			continue
		}

		if tool.External() && len(tool.Destinations) == 0 {
			continue
		}

		if _, usable, err := c.toolObjects(ctx, principal, workspace, tool); err != nil {
			return nil, err
		} else if !usable {
			continue
		}

		taken[command.Name] = true
		remote := tool
		entries = append(entries, CommandEntry{
			Name: command.Name, Description: command.Description, Hint: command.Hint,
			Source: CommandSourcePlugin, Owner: tool.Plugin, Sends: command.Prompt, remote: &remote,
		})
	}

	return entries, nil
}

// runPluginCommand calls the tool of a command with what was typed, and
// returns its text, with the objects it may come from. The call goes in the audit log, as a call of the agent.
func (c *Conversations) runPluginCommand(ctx context.Context, principal *Principal, workspace *model.Workspace, entry CommandEntry, args string) (string, []model.ObjectUse, error) {
	arguments := map[string]any{}
	if argument := entry.remote.Command.Argument; argument != "" {
		arguments[argument] = strings.TrimSpace(args)
	}

	raw, err := json.Marshal(arguments)
	if err != nil {
		return "", nil, errors.WithStack(err)
	}

	correlation := uuid.NewString()
	started := c.now()

	// A command runs when no turn is open.
	result, err := c.callRemote(ctx, *entry.remote, raw, correlation, "", entry.Sends, principal, workspace)

	c.auditCommand(ctx, principal, workspace, entry, correlation, started, err)

	if err != nil {
		var failure *RemoteFailure

		detail := "le plugin est indisponible."

		switch {
		case errors.As(err, &failure) && failure.Detail != "" && (failure.Kind == RemoteFailed || failure.Kind == RemoteInvalid || failure.Kind == RemoteRefused):
			detail = failure.Detail
		case errors.As(err, &failure) && failure.Reached() && entry.remote.External():
			detail = "l'outil a pu agir avant de s'interrompre. Vérifiez avant de relancer."
		case errors.As(err, &failure) && failure.Reached():
			detail = "l'outil s'est interrompu."
		}

		slog.WarnContext(ctx, "plugin command failed", slog.String("command", entry.Name), slog.String("correlation", correlation), slog.String("error", err.Error()))

		return "", nil, errors.WithStack(&TurnError{Code: CommandFailed, Message: "/" + entry.Name + " a échoué : " + detail})
	}

	text := strings.TrimSpace(result.Content)

	// A command carries text only: the files the tool made are named.
	if len(result.Files) > 0 {
		names := make([]string, 0, len(result.Files))
		for _, file := range result.Files {
			names = append(names, file.Name)
		}

		text = strings.TrimSpace(text + "\n\n(L'outil a produit des fichiers qu'une commande ne transmet pas : " + strings.Join(names, ", ") + ".)")
	}

	if text == "" {
		return "", nil, errors.WithStack(&TurnError{Code: CommandFailed, Message: "/" + entry.Name + " n'a rien répondu."})
	}

	return text, result.uses, nil
}

func (c *Conversations) auditCommand(ctx context.Context, principal *Principal, workspace *model.Workspace, entry CommandEntry, correlation string, started time.Time, err error) {
	if c.Audit == nil {
		return
	}

	status := "ok"
	if err != nil {
		status = "failed"
	}

	if err := c.Audit.AppendAudit(ctx, &model.AuditEntry{
		Actor: principal.User.ID, WorkspaceID: workspace.ID, Action: "command.run", Target: "/" + entry.Name + " " + entry.remote.Name,
		Decision: "allowed", Status: status, CorrelationID: correlation, StartedAt: started, DurationMs: c.now().Sub(started).Milliseconds(),
	}); err != nil {
		slog.WarnContext(ctx, "could not audit a command", slog.String("error", err.Error()))
	}
}

// RunCommand runs a command of a plugin whose answer is for the user only,
// and returns that answer. Like a turn, it waits for the open turn to end.
func (c *Conversations) RunCommand(ctx context.Context, principal *Principal, workspaceID, name, args string) (string, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return "", err
	}

	if len(args) > maxUserMessageBytes {
		return "", errors.Wrap(port.ErrInvalid, "arguments")
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return "", err
	}

	entries, err := c.chatCommands(ctx, principal, workspace, manifest)
	if err != nil {
		return "", err
	}

	for _, entry := range entries {
		switch {
		case entry.Name != name:
			continue
		case entry.Source != CommandSourcePlugin:
			return "", errors.WithStack(&TurnError{Code: CommandSends, Message: "/" + name + " ne vient pas d'un plugin : tapez-la dans la conversation."})
		case entry.Sends:
			return "", errors.WithStack(&TurnError{Code: CommandSends, Message: "/" + name + " envoie un message à l'agent : tapez-la dans la conversation."})
		}

		if err := c.idle(ctx, workspace.ID); err != nil {
			return "", err
		}

		text, _, err := c.runPluginCommand(ctx, principal, workspace, entry, args)

		return text, err
	}

	return "", errors.WithStack(&TurnError{Code: UnknownCommand, Message: "Commande inconnue : /" + name + "."})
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

	return c.chatCommands(ctx, principal, workspace, manifest)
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

// expandCommand turns "/name arguments" into the message of the command, and
// returns the objects it may come from.
func (c *Conversations) expandCommand(ctx context.Context, principal *Principal, workspace *model.Workspace, typed string) (string, []model.ObjectUse, error) {
	typed = strings.TrimSpace(typed)

	rest, ok := strings.CutPrefix(typed, "/")
	if !ok {
		return "", nil, errors.WithStack(&TurnError{Code: UnknownCommand, Message: "Une commande commence par « / »."})
	}

	name, args, _ := strings.Cut(rest, " ")
	if i := strings.IndexAny(name, "\t\n"); i >= 0 {
		name, args = name[:i], name[i:]+" "+args
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return "", nil, err
	}

	entries, err := c.chatCommands(ctx, principal, workspace, manifest)
	if err != nil {
		return "", nil, err
	}

	for _, entry := range entries {
		switch {
		case entry.Name != name || !entry.Sends:
			continue
		case entry.remote != nil:
			return c.runPluginCommand(ctx, principal, workspace, entry, args)
		default:
			return ExpandCommand(entry.content, args), nil, nil
		}
	}

	return "", nil, errors.WithStack(&TurnError{Code: UnknownCommand, Message: "Commande inconnue : /" + name + "."})
}
