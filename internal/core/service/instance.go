package service

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
)

// SourceInstance marks a server tool of the instance itself, such as
// render.pdf. It is offered and allowed as the tools of the plugins are, by
// the families server_tools_agent and server_tools_shell, but it runs in
// the process, with the person who calls it.
const SourceInstance = "instance"

// InstanceCall is one call of a tool of the instance.
type InstanceCall struct {
	Tool      string
	Arguments json.RawMessage
	Principal *Principal
	Workspace *model.Workspace
}

// InstanceTools are the server tools of the instance itself. Tools lists
// those it offers now: a tool whose service is not configured is not.
type InstanceTools interface {
	Tools() []RemoteTool
	Invoke(ctx context.Context, call InstanceCall) (*RemoteResult, error)
}

// RenderPDFTool is the name of the tool that prints a page to PDF.
const RenderPDFTool = "render.pdf"

// RenderTools offers render.pdf when the instance has a service to render
// pages: the shell prints the HTML of amatl, or any page, to PDF with it.
type RenderTools struct {
	Renders *Renders
}

var _ InstanceTools = RenderTools{}

func (t RenderTools) Tools() []RemoteTool {
	if !t.Renders.Available() {
		return nil
	}

	return []RemoteTool{{
		Name: RenderPDFTool, Plugin: "render", Source: SourceInstance,
		Description: "Print an HTML page to PDF, in the browser of the instance, and return the PDF. " +
			"The page must hold its stylesheets, fonts and pictures, as data: addresses for instance: it reaches no network. " +
			"In the shell: amatl render html doc.md | render pdf --html - > doc.pdf",
		Input: object(map[string]any{
			"html":      str("The HTML page itself, not a path: this tool does not read the files of the workspace. In the shell, --html - reads the page from the standard input."),
			"paper":     map[string]any{"type": "string", "enum": []string{"A3", "A4", "A5", "Letter", "Legal"}, "description": "The paper. Left out, the page decides with its CSS @page size, A4 when it says nothing."},
			"landscape": map[string]any{"type": "boolean", "description": "Print in landscape."},
			"wait_for":  str("A CSS selector: the browser prints once an element matches it, for a page that lays itself out with a script."),
			"name":      str("The name of the PDF file, document.pdf when left out."),
		}, "html"),
		Effects: []string{EffectRead},
	}}
}

func (t RenderTools) Invoke(ctx context.Context, call InstanceCall) (*RemoteResult, error) {
	if call.Tool != RenderPDFTool || !t.Renders.Available() {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteUnavailable})
	}

	var args struct {
		HTML      string `json:"html"`
		Paper     string `json:"paper"`
		Landscape bool   `json:"landscape"`
		WaitFor   string `json:"wait_for"`
		Name      string `json:"name"`
	}

	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: "the arguments are not a JSON object of the schema"})
	}

	// The agent that calls the tool, unlike the shell, has no standard input:
	// a page of "-" is a call meant for the shell.
	if strings.TrimSpace(args.HTML) == "-" {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: "html is the page itself, and - stands for the standard input only in the shell: print a file of the workspace from the shell, render pdf --html - < page.html > page.pdf"})
	}

	name := strings.TrimSpace(args.Name)
	if name == "" {
		name = "document.pdf"
	}

	if strings.ContainsAny(name, "/\\\x00") || len(name) > 255 {
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: "the name is a file name, without a directory"})
	}

	result, err := t.Renders.PrintPage(ctx, call.Principal, PageRequest{HTML: []byte(args.HTML), Paper: args.Paper, Landscape: args.Landscape, WaitFor: args.WaitFor})

	switch {
	case errors.Is(err, ErrRenderInvalid):
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteInvalid, Detail: strings.TrimSuffix(err.Error(), ": "+ErrRenderInvalid.Error())})
	case errors.Is(err, ErrRenderBusy):
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteFailed, Detail: "two renderings of yours are already running: wait for one to end"})
	case errors.Is(err, context.DeadlineExceeded):
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteBudget})
	case errors.Is(err, context.Canceled):
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteCancelled})
	case err != nil:
		return nil, errors.WithStack(&RemoteFailure{Kind: RemoteFailed, Detail: "the rendering failed"})
	}

	return &RemoteResult{
		Content: "Printed " + name + ".",
		Files:   []ProducedFile{{Name: name, MediaType: result.MediaType, Data: result.Data}},
	}, nil
}
