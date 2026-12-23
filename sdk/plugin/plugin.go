// Package plugin is the SDK of the server plugins of lightness.
//
// A plugin is a separate binary that declares tools and answers their calls.
// The lightness server launches it through hashicorp/go-plugin, checks its
// SHA-256 and its contract version, then talks to it over gRPC on a Unix
// socket. This module does not depend on the server: a plugin only imports
// this package.
//
// A minimal plugin:
//
//	func main() {
//		plugin.Serve(plugin.Tool{
//			Name:        "text.upper",
//			Description: "Turns a text to upper case.",
//			Input: map[string]any{
//				"type":       "object",
//				"properties": map[string]any{"text": map[string]any{"type": "string"}},
//				"required":   []any{"text"},
//			},
//			Handler: func(ctx context.Context, call plugin.Call) (plugin.Result, error) {
//				var args struct{ Text string }
//				if err := call.Bind(&args); err != nil {
//					return plugin.Result{}, err
//				}
//				return plugin.Text(strings.ToUpper(args.Text)), nil
//			},
//		})
//	}
//
// The plugin receives only the validated arguments and the files explicitly
// attached to the call. It never receives a token, a user identifier or a
// storage path, and the server applies its own checks to every file it
// returns.
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bornholm/lightness/sdk/plugin/netguard"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
)

// DataDirKey is the environment variable that carries the durable directory
// of the plugin.
const DataDirKey = "LIGHTNESS_PLUGIN_DATA_DIR"

// DataDir returns the directory the plugin keeps from one launch to the
// next, empty when its descriptor gives none. The plugin must be able to
// rebuild what it stores there: a backup of the server leaves it out.
func DataDir() string { return os.Getenv(DataDirKey) }

// ContractVersion is the version of the lightness.plugin.v1 contract this SDK
// speaks. It is the protocol version of the go-plugin handshake, so a server
// that speaks another version refuses the plugin before any call.
const ContractVersion = 1

// The magic cookie only tells a plugin binary that it was launched by
// lightness rather than by hand. It is not a secret and not a security
// control: the server relies on the SHA-256 of the binary for that.
const (
	MagicCookieKey   = "LIGHTNESS_PLUGIN_MAGIC_COOKIE"
	MagicCookieValue = "4f1c6a0e-lightness-plugin-v1"
)

// PluginName is the name of the single plugin a binary serves in the
// go-plugin plugin set.
const PluginName = "tools"

// Handshake is the go-plugin handshake of the contract.
var Handshake = goplugin.HandshakeConfig{
	ProtocolVersion:  ContractVersion,
	MagicCookieKey:   MagicCookieKey,
	MagicCookieValue: MagicCookieValue,
}

// Effect is what a tool may do besides computing its answer. A tool that
// declares none only computes on what it receives.
type Effect string

const (
	// EffectRead means the tool reads data from outside the call.
	EffectRead Effect = "read"
	// EffectTransmit means the tool sends data outside of the server.
	EffectTransmit Effect = "transmit"
	// EffectModifyExternal means the tool changes an external system.
	EffectModifyExternal Effect = "modify_external"
)

// Default budgets of a tool that declares none.
const (
	DefaultTimeout        = 30 * time.Second
	DefaultMaxInputBytes  = 1 << 20
	DefaultMaxOutputBytes = 8 << 20
)

// grpcOverhead is the room left in a gRPC message beyond the budgets, for the
// framing of the fields.
const grpcOverhead = 64 << 10

// MaxContextBytes bounds what a call carries besides its arguments: the
// settings of the caller, the settings of the descriptor and the allowed
// hosts. It does not count in the input budget of a tool.
const MaxContextBytes = 1 << 20

// Tool declares one tool of the plugin.
type Tool struct {
	// Name is the qualified identifier of the tool, such as
	// documents.render_pdf: lowercase words joined by dots, at least two.
	Name string
	// Description tells the model what the tool does.
	Description string
	// Input is the JSON Schema of the arguments. Nil accepts any object.
	Input map[string]any
	// ObjectType, when set, is the type of the objects the tool works on: see
	// Call.Objects. The tool does not exist for somebody who may use none.
	ObjectType string
	// Output is the JSON Schema of the JSON content of the result. Nil when
	// the tool answers with text.
	Output map[string]any
	// Timeout is the time budget of one call. Zero means DefaultTimeout.
	Timeout time.Duration
	// MaxInputBytes bounds the arguments and attachments of one call. Zero
	// means DefaultMaxInputBytes.
	MaxInputBytes int64
	// MaxOutputBytes bounds the content and files of one result. Zero means
	// DefaultMaxOutputBytes.
	MaxOutputBytes int64
	// Effects lists what the tool may do besides computing. The server knows
	// nothing else: an effect left out is an effect the tool must not have.
	Effects []Effect
	// Command, when set, makes the tool a command of the conversation too.
	Command *Command
	// Handler answers the calls of the tool.
	Handler Handler
}

// Command makes a tool a command of the conversation: the user types
// "/<name> <text>" and the server calls the tool, with the text in the
// property Argument of the arguments.
type Command struct {
	// Name is typed after "/": lower case letters, digits, "-" and "_",
	// starting with a letter. help, compact and reset belong to the server.
	Name string
	// Description says what the command does, in 300 characters at most.
	Description string
	// Hint says what to type after the name, in 80 characters at most.
	Hint string
	// Argument is the property of the input schema, a string, that
	// receives what the user typed. Empty when the tool takes no argument.
	Argument string
	// Prompt sends the text the tool returns to the agent, as the user's
	// message. Without it, the text is shown to the user only.
	Prompt bool
}

var commandName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// CheckCommand tells what is wrong with the command of a tool whose input
// schema is input, if anything. The server applies the same check.
func CheckCommand(command Command, input map[string]any) error {
	switch {
	case !commandName.MatchString(command.Name):
		return errors.Errorf("command %q: the name is lower case letters, digits, - and _, starting with a letter", command.Name)
	case command.Name == "help" || command.Name == "compact" || command.Name == "reset":
		return errors.Errorf("command %q: the name belongs to the server", command.Name)
	case strings.TrimSpace(command.Description) == "" || utf8.RuneCountInString(command.Description) > 300:
		return errors.Errorf("command %q: the description is required, 300 characters at most", command.Name)
	case utf8.RuneCountInString(command.Hint) > 80:
		return errors.Errorf("command %q: the hint holds 80 characters at most", command.Name)
	}

	// The command fills one property at most: the tool may not require
	// another.
	required, _ := input["required"].([]any)
	for _, name := range required {
		if name != command.Argument {
			return errors.Errorf("command %q: the input schema requires %v, which the command cannot give", command.Name, name)
		}
	}

	if command.Argument == "" {
		return nil
	}

	properties, _ := input["properties"].(map[string]any)
	property, _ := properties[command.Argument].(map[string]any)

	if kind, _ := property["type"].(string); kind != "string" {
		return errors.Errorf("command %q: the argument %q is not a string property of the input schema", command.Name, command.Argument)
	}

	return nil
}

// Handler answers one call. An error is shown to the model as the failure of
// the tool, so it must not hold anything the model should not read.
type Handler func(ctx context.Context, call Call) (Result, error)

// File is a file attached to a call or produced by it.
type File struct {
	Name      string
	MediaType string
	Content   []byte
}

// Call is one call of a tool: the validated arguments and the files attached
// to it, nothing else.
type Call struct {
	Tool        string
	Arguments   json.RawMessage
	Attachments []File
	// CorrelationID ties the call to the logs of the server. It is opaque.
	CorrelationID string
	// Settings are the effective settings of the caller, a JSON object with
	// one value per field of the family the plugin declares, defaults
	// included. Empty when the plugin declares none.
	Settings json.RawMessage
	// TurnID identifies the turn of the agent the call belongs to, for a
	// plugin that counts calls per turn. It is opaque, and empty outside a
	// turn.
	TurnID string
	// Deployment holds the settings of the descriptor of the plugin, a JSON
	// object the operator writes, such as the address of a service. Empty
	// when the descriptor has none.
	Deployment json.RawMessage
	// AllowedHosts are the internal hosts the operator lets the plugin
	// reach, for a plugin with network access. See Dialer.
	AllowedHosts []string
	// Objects are the ones the caller may use, for a tool with an ObjectType.
	// There is at least one. Never go beyond them: search in nothing else,
	// and answer for anything else as if it did not exist.
	Objects []Object
}

// Dialer returns the dialer a plugin with network access opens its
// connections with: public addresses only, and the internal hosts the
// operator admitted. It resolves names over TCP: the isolation of a plugin
// with network access closes UDP. A plugin that dials otherwise may reach
// the network of the server.
func (c Call) Dialer() *netguard.Dialer {
	return &netguard.Dialer{AllowedHosts: append([]string(nil), c.AllowedHosts...), Resolver: netguard.TCPResolver}
}

// BindSettings decodes the effective settings of the caller into v.
func (c Call) BindSettings(v any) error {
	if len(c.Settings) == 0 {
		return nil
	}

	return errors.Wrap(json.Unmarshal(c.Settings, v), "decode settings")
}

// BindDeployment decodes the settings of the descriptor into v.
func (c Call) BindDeployment(v any) error {
	if len(c.Deployment) == 0 {
		return nil
	}

	return errors.Wrap(json.Unmarshal(c.Deployment, v), "decode deployment settings")
}

// Bind decodes the arguments into v.
func (c Call) Bind(v any) error {
	if len(c.Arguments) == 0 {
		return nil
	}

	return errors.Wrap(json.Unmarshal(c.Arguments, v), "decode arguments")
}

// Result is the answer of a call. Either Text or JSON is read by the model;
// when both are set, JSON wins.
type Result struct {
	Text  string
	JSON  json.RawMessage
	Files []File
}

// Text returns a result made of a text.
func Text(text string) Result {
	return Result{Text: text}
}

// JSON returns a result made of the JSON encoding of v.
func JSON(v any) (Result, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return Result{}, errors.Wrap(err, "encode result")
	}

	return Result{JSON: data}, nil
}

var toolName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// ValidName tells whether name is a qualified tool identifier.
func ValidName(name string) bool {
	return toolName.MatchString(name)
}

// normalize checks the declaration of the tools and fills the default
// budgets.
func normalize(tools []Tool) ([]Tool, error) {
	if len(tools) == 0 {
		return nil, errors.New("no tool declared")
	}

	seen := make(map[string]bool, len(tools))
	out := make([]Tool, 0, len(tools))

	for _, tool := range tools {
		if !ValidName(tool.Name) {
			return nil, errors.Errorf("tool %q: the name must be a qualified identifier such as documents.render_pdf", tool.Name)
		}
		if seen[tool.Name] {
			return nil, errors.Errorf("tool %q: declared twice", tool.Name)
		}
		seen[tool.Name] = true

		if tool.Handler == nil {
			return nil, errors.Errorf("tool %q: no handler", tool.Name)
		}
		for _, effect := range tool.Effects {
			if _, ok := effectToProto[effect]; !ok {
				return nil, errors.Errorf("tool %q: unknown effect %q", tool.Name, effect)
			}
		}
		if tool.Timeout < 0 || tool.MaxInputBytes < 0 || tool.MaxOutputBytes < 0 {
			return nil, errors.Errorf("tool %q: negative budget", tool.Name)
		}
		if tool.Timeout == 0 {
			tool.Timeout = DefaultTimeout
		}
		if tool.MaxInputBytes == 0 {
			tool.MaxInputBytes = DefaultMaxInputBytes
		}
		if tool.MaxOutputBytes == 0 {
			tool.MaxOutputBytes = DefaultMaxOutputBytes
		}
		if tool.Input == nil {
			tool.Input = map[string]any{"type": "object"}
		}
		if tool.Command != nil {
			if err := CheckCommand(*tool.Command, tool.Input); err != nil {
				return nil, errors.Errorf("tool %q: %v", tool.Name, err)
			}
		}

		out = append(out, tool)
	}

	return out, nil
}

// Plugin declares a whole plugin: its tools and, optionally, the family of
// settings it adds to the policies.
type Plugin struct {
	Tools []Tool
	// Settings, when set, adds a family to the policies: the administrator
	// sets its fields for the instance and each role, and each call
	// receives the effective values of its caller.
	Settings *Settings
	// Job, when set, is work the server runs in the background.
	Job *Job
	// Objects are the types of the objects people create for the plugin in
	// the pages of lightness, for its job and its tools.
	Objects []ObjectType
}

// Serve serves the tools to the lightness server and returns when the server
// stops the plugin. A binary launched by hand prints a short notice and exits.
// An invalid declaration is reported on the standard error and ends the
// process, since the server could not use the plugin anyway.
func Serve(tools ...Tool) {
	ServePlugin(Plugin{Tools: tools})
}

// ServePlugin serves a plugin with its family of settings, as Serve does for
// tools alone.
func ServePlugin(p Plugin) {
	if p.Settings != nil {
		if err := CheckSettings(*p.Settings); err != nil {
			fmt.Fprintf(os.Stderr, "lightness plugin: %v\n", err)
			os.Exit(1)
		}
	}

	if p.Job != nil {
		job, err := normalizeJob(*p.Job)
		if err != nil {
			fmt.Fprintf(os.Stderr, "lightness plugin: %v\n", err)
			os.Exit(1)
		}
		p.Job = &job
	}

	if err := checkObjectUse(p); err != nil {
		fmt.Fprintf(os.Stderr, "lightness plugin: %v\n", err)
		os.Exit(1)
	}

	serve(Handshake, p)
}

func checkObjectUse(p Plugin) error {
	if err := CheckObjectTypes(p.Objects); err != nil {
		return err
	}

	known := map[string]bool{"": true}
	for _, t := range p.Objects {
		known[t.ID] = true
	}
	for _, tool := range p.Tools {
		if !known[tool.ObjectType] {
			return errors.Errorf("tool %q: unknown type of object %q", tool.Name, tool.ObjectType)
		}
	}

	return nil
}

// ServeConfig serves the tools with an explicit handshake. It exists for
// tests that need a plugin speaking another contract version; a plugin calls
// Serve.
func ServeConfig(handshake goplugin.HandshakeConfig, tools []Tool) {
	serve(handshake, Plugin{Tools: tools})
}

func serve(handshake goplugin.HandshakeConfig, p Plugin) {
	tools, err := normalize(p.Tools)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lightness plugin: %v\n", err)
		os.Exit(1)
	}

	// The messages of a job are small, but not smaller than this. Objects
	// travel with a call and at the start of a job.
	limit := int64(2 << 20)
	for _, tool := range tools {
		limit = max(limit, tool.MaxInputBytes, tool.MaxOutputBytes)
	}
	limit += grpcOverhead + MaxContextBytes
	if len(p.Objects) > 0 {
		limit += MaxObjectsBytes
	}

	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: handshake,
		Plugins:         goplugin.PluginSet{PluginName: &GRPCPlugin{Tools: tools, Settings: p.Settings, Job: p.Job, Objects: p.Objects}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			opts = append(opts,
				grpc.MaxRecvMsgSize(int(limit)),
				grpc.MaxSendMsgSize(int(limit)),
			)

			return grpc.NewServer(opts...)
		},
	})
}

// PluginSet is the go-plugin plugin set of the contract. The server calls it
// with no tool to get the client side.
func PluginSet(tools []Tool) goplugin.PluginSet {
	return goplugin.PluginSet{PluginName: &GRPCPlugin{Tools: tools}}
}
