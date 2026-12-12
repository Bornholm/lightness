package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
)

func noop(context.Context, Call) (Result, error) { return Text("ok"), nil }

func TestNormalize(t *testing.T) {
	tools, err := normalize([]Tool{{Name: "documents.render_pdf", Handler: noop}})
	if err != nil {
		t.Fatal(err)
	}

	tool := tools[0]
	if tool.Timeout != DefaultTimeout || tool.MaxInputBytes != DefaultMaxInputBytes || tool.MaxOutputBytes != DefaultMaxOutputBytes {
		t.Errorf("budgets = %v %d %d, want the defaults", tool.Timeout, tool.MaxInputBytes, tool.MaxOutputBytes)
	}
	if tool.Input["type"] != "object" {
		t.Errorf("input = %v, want any object", tool.Input)
	}
}

func TestNormalizeRefuses(t *testing.T) {
	cases := map[string][]Tool{
		"no tool":        nil,
		"bare name":      {{Name: "render", Handler: noop}},
		"upper case":     {{Name: "Documents.Render", Handler: noop}},
		"no handler":     {{Name: "a.b"}},
		"twice":          {{Name: "a.b", Handler: noop}, {Name: "a.b", Handler: noop}},
		"unknown effect": {{Name: "a.b", Handler: noop, Effects: []Effect{"delete_everything"}}},
		"negative":       {{Name: "a.b", Handler: noop, Timeout: -time.Second}},
	}

	for name, tools := range cases {
		if _, err := normalize(tools); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDescribeAndInvoke(t *testing.T) {
	tools, err := normalize([]Tool{{
		Name:    "text.upper",
		Effects: []Effect{EffectTransmit},
		Handler: func(_ context.Context, call Call) (Result, error) {
			var args struct{ Text string }
			if err := call.Bind(&args); err != nil {
				return Result{}, err
			}
			return Result{Text: args.Text, Files: []File{{Name: "a.txt", MediaType: "text/plain", Content: call.Attachments[0].Content}}}, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	srv := &server{tools: map[string]Tool{"text.upper": tools[0]}, order: []string{"text.upper"}}

	desc, err := srv.Describe(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if desc.GetContractVersion() != ContractVersion || len(desc.GetTools()) != 1 {
		t.Fatalf("describe = %v", desc)
	}
	if effect, ok := EffectFromProto(desc.GetTools()[0].GetEffects()[0]); !ok || effect != EffectTransmit {
		t.Errorf("effect = %v", effect)
	}

	res, err := srv.Invoke(context.Background(), &pluginv1.InvokeRequest{
		Tool:        "text.upper",
		Arguments:   []byte(`{"text":"bonjour"}`),
		Attachments: []*pluginv1.File{{Name: "in.txt", MediaType: "text/plain", Content: []byte("x")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetText() != "bonjour" || len(res.GetFiles()) != 1 || string(res.GetFiles()[0].GetContent()) != "x" {
		t.Errorf("invoke = %v", res)
	}

	res, err = srv.Invoke(context.Background(), &pluginv1.InvokeRequest{Tool: "text.upper", Arguments: []byte(`not json`)})
	if err != nil || res.GetError() == "" {
		t.Errorf("a failing handler must answer its error in the response, got %v, %v", res, err)
	}
}
