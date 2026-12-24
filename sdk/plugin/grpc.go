package plugin

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GRPCPlugin binds the contract to go-plugin. On the plugin side it serves
// Tools; on the server side its client is a pluginv1.PluginClient.
type GRPCPlugin struct {
	goplugin.NetRPCUnsupportedPlugin

	Tools []Tool
	// Settings is the family of settings of the plugin, nil when it has
	// none.
	Settings *Settings
	// Job is the background job of the plugin, nil when it has none.
	Job *Job
	// Objects are the types of objects of the plugin.
	Objects []ObjectType
}

// GRPCServer registers the tools on the gRPC server of the plugin.
func (p *GRPCPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	srv := &server{tools: make(map[string]Tool, len(p.Tools)), settings: p.Settings, job: p.Job, objects: p.Objects}
	for _, tool := range p.Tools {
		srv.tools[tool.Name] = tool
		srv.order = append(srv.order, tool.Name)
	}

	pluginv1.RegisterPluginServer(s, srv)

	return nil
}

// GRPCClient returns the client of the contract.
func (p *GRPCPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return pluginv1.NewPluginClient(c), nil
}

var effectToProto = map[Effect]pluginv1.Effect{
	EffectRead:           pluginv1.Effect_EFFECT_READ,
	EffectTransmit:       pluginv1.Effect_EFFECT_TRANSMIT,
	EffectModifyExternal: pluginv1.Effect_EFFECT_MODIFY_EXTERNAL,
}

// EffectFromProto returns the effect of a protobuf value, and false for a
// value this version does not know.
func EffectFromProto(e pluginv1.Effect) (Effect, bool) {
	for effect, value := range effectToProto {
		if value == e {
			return effect, true
		}
	}

	return "", false
}

type server struct {
	pluginv1.UnimplementedPluginServer

	tools    map[string]Tool
	order    []string
	settings *Settings
	job      *Job
	objects  []ObjectType
	// jobMu is held by the run in progress, previewMu by the preview.
	jobMu, previewMu sync.Mutex
}

func (s *server) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	res := &pluginv1.DescribeResponse{ContractVersion: ContractVersion}

	if s.settings != nil {
		settings, err := json.Marshal(s.settings)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode settings: %v", err)
		}

		res.Settings = settings
	}

	if s.job != nil {
		res.Job = &pluginv1.Job{Label: s.job.Label, IntervalSeconds: uint32(s.job.Interval / time.Second), Preview: s.job.Preview != nil}
	}

	if len(s.objects) > 0 {
		objects, err := json.Marshal(s.objects)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode the types of objects: %v", err)
		}

		res.Objects = objects
	}

	for _, name := range s.order {
		tool := s.tools[name]

		input, err := json.Marshal(tool.Input)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "tool %s: encode input schema: %v", name, err)
		}

		var output []byte
		if tool.Output != nil {
			if output, err = json.Marshal(tool.Output); err != nil {
				return nil, status.Errorf(codes.Internal, "tool %s: encode output schema: %v", name, err)
			}
		}

		effects := make([]pluginv1.Effect, 0, len(tool.Effects))
		for _, effect := range tool.Effects {
			effects = append(effects, effectToProto[effect])
		}

		var command *pluginv1.Command
		if tool.Command != nil {
			command = &pluginv1.Command{
				Name: tool.Command.Name, Description: tool.Command.Description, Hint: tool.Command.Hint,
				Argument: tool.Command.Argument, Prompt: tool.Command.Prompt,
			}
		}

		res.Tools = append(res.Tools, &pluginv1.Tool{
			Command:        command,
			ObjectType:     tool.ObjectType,
			Name:           tool.Name,
			Description:    tool.Description,
			InputSchema:    input,
			OutputSchema:   output,
			TimeoutMs:      uint32(tool.Timeout.Milliseconds()),
			MaxInputBytes:  uint64(tool.MaxInputBytes),
			MaxOutputBytes: uint64(tool.MaxOutputBytes),
			Effects:        effects,
		})
	}

	return res, nil
}

// Invoke runs the handler. A failure of the tool travels in the response, so
// that a gRPC error always means a failure of the plugin itself. A panic is
// not recovered: the state of a plugin that panicked is unknown, and the
// server treats its death as an incident.
func (s *server) Invoke(ctx context.Context, req *pluginv1.InvokeRequest) (*pluginv1.InvokeResponse, error) {
	tool, ok := s.tools[req.GetTool()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "unknown tool %q", req.GetTool())
	}

	call := Call{
		Tool:          req.GetTool(),
		Arguments:     json.RawMessage(req.GetArguments()),
		CorrelationID: req.GetCorrelationId(),
		Settings:      json.RawMessage(req.GetSettings()),
		TurnID:        req.GetTurnId(),
		Deployment:    json.RawMessage(req.GetDeployment()),
		AllowedHosts:  req.GetNetworkAllowedHosts(),
		Objects:       objectsFromProto(req.GetObjects()),
	}
	for _, f := range req.GetAttachments() {
		call.Attachments = append(call.Attachments, File{Name: f.GetName(), MediaType: f.GetMediaType(), Content: f.GetContent()})
	}

	result, err := tool.Handler(ctx, call)
	if err != nil {
		return &pluginv1.InvokeResponse{Error: errorMessage(err)}, nil
	}

	res := &pluginv1.InvokeResponse{}
	switch {
	case result.JSON != nil:
		res.Content = &pluginv1.InvokeResponse_Json{Json: result.JSON}
	default:
		res.Content = &pluginv1.InvokeResponse_Text{Text: result.Text}
	}
	for _, f := range result.Files {
		res.Files = append(res.Files, &pluginv1.File{Name: f.Name, MediaType: f.MediaType, Content: f.Content})
	}

	return res, nil
}

func errorMessage(err error) string {
	if msg := err.Error(); msg != "" {
		return msg
	}

	return "the tool failed"
}
