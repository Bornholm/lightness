package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
)

// ShellCommand is a command of the shell that runs server tools: one per
// source, one subcommand per tool.
type ShellCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Stdin tells the shell to hand the standard input over: a property
	// may read it.
	Stdin bool `json:"stdin"`

	tools []RemoteTool
}

// Shellable tells whether a tool may become a command of the shell. A
// script cannot wait for a person to confirm, so only a tool without an
// external effect qualifies: for an MCP server, a tool classified read.
func Shellable(tool RemoteTool) bool {
	return !tool.External()
}

// shellCommands groups the tools the principal may run from the shell of a
// workspace by command. The policy is the one in force now.
func (c *Conversations) shellCommands(ctx context.Context, principal *Principal, workspace *model.Workspace) ([]ShellCommand, error) {
	remotes, err := c.remoteTools(ctx, principal)
	if err != nil {
		return nil, err
	}

	restriction := Restriction(workspace)
	byName := map[string]*ShellCommand{}

	var names []string

	for _, tool := range remotes {
		command, _, _ := strings.Cut(tool.Name, ".")

		switch {
		case !Shellable(tool),
			!principal.Policies.Evaluate(model.ResourceServerToolShell, tool.Name, restriction).Allowed,
			c.CommandTaken != nil && c.CommandTaken(command):
			continue
		}

		if _, usable, err := c.toolObjects(ctx, principal, workspace, tool); err != nil {
			return nil, err
		} else if !usable {
			continue
		}

		entry, ok := byName[command]
		if !ok {
			entry = &ShellCommand{Name: command, Stdin: true, Description: "server tools of " + sourceName(tool)}
			byName[command] = entry
			names = append(names, command)
		}

		entry.tools = append(entry.tools, tool)
	}

	sort.Strings(names)

	commands := make([]ShellCommand, 0, len(names))
	for _, name := range names {
		commands = append(commands, *byName[name])
	}

	return commands, nil
}

func sourceName(tool RemoteTool) string {
	if tool.Source == SourceInstance {
		return "the instance"
	}

	if tool.Source == SourceMCP {
		if tool.Label != "" {
			return "the MCP server " + tool.Label
		}

		return "the MCP server " + tool.Plugin
	}

	return "the plugin " + tool.Plugin
}

// ShellCommands lists the commands of server tools of a workspace.
func (c *Conversations) ShellCommands(ctx context.Context, principal *Principal, workspaceID string) ([]ShellCommand, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	return c.shellCommands(ctx, principal, workspace)
}

// openTurnID returns the turn open on a workspace, if any: a script the agent
// runs belongs to it. Empty for the terminal of a workspace with no turn
// open.
func (c *Conversations) openTurnID(ctx context.Context, workspaceID string) string {
	turn, err := c.Store.LastTurn(ctx, workspaceID)
	if err != nil || !turn.Status.Open() {
		return ""
	}

	return turn.ID
}

// ShellCall is one run of a command of server tools, as the shell hands it.
type ShellCall struct {
	Command string
	Args    []string
	Stdin   []byte
}

// ShellOutcome is how the command ended, and what the audit records of it.
type ShellOutcome struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	// Tool is the qualified identifier of the tool called, if any.
	Tool string
	// Decision is allowed or refused, Status how the call ended.
	Decision    string
	Status      string
	Correlation string
}

// Exit codes of a command of server tools.
const (
	ShellExitFailed  = 1
	ShellExitUsage   = 2
	ShellExitRefused = 126
)

func usage(outcome *ShellOutcome, format string, args ...any) *ShellOutcome {
	outcome.Stderr = append(outcome.Stderr, fmt.Sprintf(format, args...)+"\n"...)
	outcome.ExitCode, outcome.Status = ShellExitUsage, "usage"

	return outcome
}

// RunShellCall runs a command of server tools for the shell of a
// workspace. Everything the browser could have checked is checked again: the
// workspace, the right to the tool in the shell, and its class.
func (c *Conversations) RunShellCall(ctx context.Context, principal *Principal, workspaceID string, call ShellCall) (*ShellOutcome, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	commands, err := c.shellCommands(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	outcome := &ShellOutcome{Decision: "allowed", Status: "ok"}

	index := slices.IndexFunc(commands, func(command ShellCommand) bool { return command.Name == call.Command })
	if index < 0 {
		outcome.Decision, outcome.Status, outcome.ExitCode = "refused", "refused", ShellExitRefused
		outcome.Stderr = []byte(call.Command + ": no server tool of this command is allowed in the shell\n")

		return outcome, nil
	}

	command := commands[index]

	if len(call.Args) == 0 {
		outcome.Stderr = commandHelp(command)

		return usage(outcome, "%s: name a tool", command.Name), nil
	}

	if isHelp(call.Args[0]) {
		outcome.Stdout = commandHelp(command)

		return outcome, nil
	}

	name := command.Name + "." + call.Args[0]
	outcome.Tool = name

	tool, found := findRemote(command.tools, name)
	if !found {
		return c.refuseTool(ctx, principal, outcome, name, command.Name+" "+call.Args[0])
	}

	if slices.ContainsFunc(call.Args[1:], isHelp) {
		outcome.Stdout = toolHelp(command.Name, call.Args[0], tool)

		return outcome, nil
	}

	arguments, err := shellArguments(tool.Input, call.Args[1:], call.Stdin)
	if err != nil {
		return usage(outcome, "%s %s: %s (see %s %s --help)", command.Name, call.Args[0], err.Error(), command.Name, call.Args[0]), nil
	}

	// One call never lasts longer than a whole script may. hardness
	// starts no call once the time of the script is spent, so a
	// script holds the server for twice that time at most.
	timeout := time.Duration(principal.Policies.Limits().ScriptTimeoutMs) * time.Millisecond
	if timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	outcome.Correlation = uuid.NewString()

	// Without a turn, the user runs it in the terminal, which no model reads.
	turnID := c.openTurnID(ctx, workspace.ID)

	result, err := c.callRemote(ctx, tool, arguments, outcome.Correlation, turnID, turnID != "", principal, workspace)
	if err != nil {
		var failure *RemoteFailure
		if !errors.As(err, &failure) {
			return nil, err
		}

		outcome.ExitCode, outcome.Status = ShellExitFailed, string(failure.Kind)
		outcome.Stderr = []byte(shellFailure(command.Name+" "+call.Args[0], failure) + "\n")

		return outcome, nil
	}

	outcome.Stdout = shellOutput(result)

	return outcome, nil
}

// refuseTool answers a subcommand that is not a tool the shell may run, and
// says whether it exists at all.
func (c *Conversations) refuseTool(ctx context.Context, principal *Principal, outcome *ShellOutcome, name, label string) (*ShellOutcome, error) {
	remotes, err := c.remoteTools(ctx, principal)
	if err != nil {
		return nil, err
	}

	if _, exists := findRemote(remotes, name); !exists {
		outcome.Tool = ""

		return usage(outcome, "%s: unknown tool", label), nil
	}

	outcome.Decision, outcome.Status, outcome.ExitCode = "refused", "refused", ShellExitRefused
	outcome.Stderr = []byte(label + ": this tool is not allowed in the shell\n")

	return outcome, nil
}

func findRemote(tools []RemoteTool, name string) (RemoteTool, bool) {
	for _, tool := range tools {
		if tool.Name == name {
			return tool, true
		}
	}

	return RemoteTool{}, false
}

func isHelp(arg string) bool {
	return arg == "--help" || arg == "-h" || arg == "help"
}

func shellFailure(label string, failure *RemoteFailure) string {
	switch failure.Kind {
	case RemoteFailed:
		return label + ": " + failure.Detail
	case RemoteInvalid:
		return label + ": arguments refused: " + failure.Detail
	case RemoteBudget:
		return label + ": the tool ran out of time or its answer was too large"
	case RemoteCancelled:
		return label + ": cancelled"
	case RemoteReauth, RemoteRefused:
		return label + ": " + failure.Detail
	case RemoteUnavailable:
		if failure.IncidentID != "" {
			return label + ": the tool is unavailable (incident " + failure.IncidentID + ")"
		}

		return label + ": the tool is unavailable"
	default:
		if failure.IncidentID != "" {
			return label + ": the tool failed (incident " + failure.IncidentID + ")"
		}

		return label + ": the tool failed"
	}
}

// shellOutput is what a result prints: the files it produced, for a
// redirection to a file, or else its text. JSON is indented, one value per
// line, for grep and the other line tools.
func shellOutput(result *RemoteResult) []byte {
	if len(result.Files) > 0 {
		var out []byte
		for _, file := range result.Files {
			out = append(out, file.Data...)
		}

		return out
	}

	content := strings.TrimSpace(result.Content)
	if content == "" {
		return nil
	}

	if (content[0] == '{' || content[0] == '[') && json.Valid([]byte(content)) {
		var indented bytes.Buffer
		if err := json.Indent(&indented, []byte(content), "", "  "); err == nil {
			content = indented.String()
		}
	}

	return []byte(content + "\n")
}

// property is one entry of the properties of an input schema.
type property struct {
	name     string
	kind     string
	items    string
	required bool
	text     string
}

func schemaType(value any) string {
	switch t := value.(type) {
	case string:
		return t
	case []any:
		for _, entry := range t {
			if name, _ := entry.(string); name != "" && name != "null" {
				return name
			}
		}
	}

	return ""
}

func properties(input map[string]any) []property {
	raw, _ := input["properties"].(map[string]any)
	required, _ := input["required"].([]any)

	out := make([]property, 0, len(raw))

	for name, value := range raw {
		definition, _ := value.(map[string]any)
		p := property{name: name, kind: schemaType(definition["type"])}

		if items, ok := definition["items"].(map[string]any); ok {
			p.items = schemaType(items["type"])
		}

		p.text, _ = definition["description"].(string)
		p.required = slices.Contains(required, any(name))
		out = append(out, p)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].required != out[j].required {
			return out[i].required
		}

		return out[i].name < out[j].name
	})

	return out
}

func findProperty(props []property, option string) (property, bool) {
	for _, p := range props {
		if p.name == option || strings.ReplaceAll(p.name, "_", "-") == option {
			return p, true
		}
	}

	return property{}, false
}

// shellArguments turns the options of a command into the arguments of the
// tool: --key value, --key for a boolean, the option repeated for an array,
// --json for the whole object. A value of "-" reads the standard input.
func shellArguments(input map[string]any, args []string, stdin []byte) (json.RawMessage, error) {
	props := properties(input)
	arguments := map[string]any{}
	stdinUsed := false

	read := func(value string) (string, error) {
		if value != "-" {
			return value, nil
		}

		if stdinUsed {
			return "", errors.New("the standard input can be read once")
		}

		stdinUsed = true

		return strings.TrimSuffix(string(stdin), "\n"), nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") || arg == "--" {
			return nil, errors.Errorf("unexpected argument %q", arg)
		}

		option, value, hasValue := strings.Cut(arg[2:], "=")

		if option == "json" {
			if !hasValue {
				if i+1 >= len(args) {
					return nil, errors.New("--json needs a value")
				}

				i++
				value = args[i]
			}

			text, err := read(value)
			if err != nil {
				return nil, err
			}

			object := map[string]any{}
			if err := json.Unmarshal([]byte(text), &object); err != nil || object == nil {
				return nil, errors.New("--json needs a JSON object")
			}

			for key, entry := range object {
				arguments[key] = entry
			}

			continue
		}

		p, ok := findProperty(props, option)
		if !ok {
			return nil, errors.Errorf("unknown option --%s", option)
		}

		if p.kind == "boolean" && !hasValue {
			arguments[p.name] = true

			continue
		}

		if !hasValue {
			if i+1 >= len(args) {
				return nil, errors.Errorf("--%s needs a value", option)
			}

			i++
			value = args[i]
		}

		text, err := read(value)
		if err != nil {
			return nil, err
		}

		if p.kind == "array" {
			converted, err := convert(p.items, text)
			if err != nil {
				return nil, errors.Errorf("--%s: %s", option, err.Error())
			}

			list, _ := arguments[p.name].([]any)
			arguments[p.name] = append(list, converted)

			continue
		}

		converted, err := convert(p.kind, text)
		if err != nil {
			return nil, errors.Errorf("--%s: %s", option, err.Error())
		}

		arguments[p.name] = converted
	}

	for _, p := range props {
		if _, set := arguments[p.name]; p.required && !set {
			return nil, errors.Errorf("--%s is required", p.name)
		}
	}

	out, err := json.Marshal(arguments)

	return out, errors.WithStack(err)
}

func convert(kind, text string) (any, error) {
	switch kind {
	case "integer":
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return nil, errors.New("an integer is expected")
		}

		return n, nil
	case "number":
		n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return nil, errors.New("a number is expected")
		}

		return n, nil
	case "boolean":
		b, err := strconv.ParseBool(strings.TrimSpace(text))
		if err != nil {
			return nil, errors.New("true or false is expected")
		}

		return b, nil
	case "object", "array":
		var value any
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			return nil, errors.New("JSON is expected")
		}

		return value, nil
	case "string":
		return text, nil
	default:
		// A property without a type takes JSON when it is JSON, a string
		// otherwise.
		var value any
		if err := json.Unmarshal([]byte(text), &value); err == nil {
			return value, nil
		}

		return text, nil
	}
}

func firstSentence(text string) string {
	text = strings.Join(strings.Fields(text), " ")

	if i := strings.Index(text, ". "); i >= 0 {
		text = text[:i+1]
	}

	if len([]rune(text)) > 100 {
		text = string([]rune(text)[:99]) + "…"
	}

	return text
}

func commandHelp(command ShellCommand) []byte {
	var b strings.Builder

	fmt.Fprintf(&b, "Usage: %s <tool> [options]\n\nTools of %s:\n", command.Name, strings.TrimPrefix(command.Description, "server tools of "))

	width := 0
	for _, tool := range command.tools {
		width = max(width, len(strings.TrimPrefix(tool.Name, command.Name+".")))
	}

	for _, tool := range command.tools {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, strings.TrimPrefix(tool.Name, command.Name+"."), firstSentence(tool.Description))
	}

	fmt.Fprintf(&b, "\nRun \"%s <tool> --help\" for the options of a tool.\n", command.Name)

	return []byte(b.String())
}

func toolHelp(command, sub string, tool RemoteTool) []byte {
	var b strings.Builder

	fmt.Fprintf(&b, "Usage: %s %s [options]\n\n", command, sub)

	if description := strings.TrimSpace(tool.Description); description != "" {
		b.WriteString(description + "\n\n")
	}

	type row struct{ left, right string }

	rows := []row{}

	for _, p := range properties(tool.Input) {
		left := "--" + p.name
		switch p.kind {
		case "boolean":
		case "array":
			left += " <" + orDefault(p.items, "value") + ">"
		default:
			left += " <" + orDefault(p.kind, "value") + ">"
		}

		var notes []string
		if p.required {
			notes = append(notes, "required")
		}

		if p.kind == "array" {
			notes = append(notes, "repeat for each value")
		}

		right := strings.Join(strings.Fields(p.text), " ")
		if len(notes) > 0 {
			right = "(" + strings.Join(notes, ", ") + ") " + right
		}

		rows = append(rows, row{left, strings.TrimSpace(right)})
	}

	rows = append(rows, row{"--json <object>", "every argument as one JSON object"}, row{"--help", "show this help"})

	width := 0
	for _, r := range rows {
		width = max(width, len(r.left))
	}

	b.WriteString("Options:\n")

	for _, r := range rows {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, r.left, r.right)
	}

	b.WriteString("\nA value of \"-\" reads the standard input.\n")

	return []byte(b.String())
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
