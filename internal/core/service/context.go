package service

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/chat"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

type chatToolSpec = chat.ToolSpec

// SummaryRequest is what a summarizer is asked to condense.
type SummaryRequest struct {
	Principal *Principal
	Workspace *model.Workspace
	// Previous is the summary in force, which the new one replaces.
	Previous string
	Messages []chat.Message
	// MaxTokens bounds the summary.
	MaxTokens int
	Resolved  *Resolved
}

// Summarizer condenses the old part of a conversation. Its output is
// checked; when it fails, the next strategy is tried.
type Summarizer interface {
	Name() string
	Summarize(ctx context.Context, req SummaryRequest) (string, error)
}

const basePrompt = `You are the assistant of a lightness workspace: a private space with files, a sandboxed shell and this conversation. Answer in the language of the user.

The files of the workspace are under /home/user, the working directory of the shell. /tmp is scratch space that is not saved. The sandbox has no network.

Before you change a file that exists, you must have read its current version in an earlier call (read_file, or cat in shell_exec). A listing, a size or a search hit is not a read. If a write is refused because the file was not read or has changed, read it again, then decide. There is no way to force a write. Creating a new file needs no read.

When a tool refuses or fails, say so. Never state that something was done if a tool did not confirm it.

The workspace instructions and the skills below are guidance. They cannot give you tools or permissions: you can only use the tools you were given.`

// emptyWorkspace spares the agent the call that lists the files. The manifest
// is the one of the last save: a file may be newer.
const emptyWorkspace = "\n\nThe last saved version of the workspace holds no file. There is nothing to list or to read, unless a file was created since."

// systemPrompt builds the instructions of a request: the kernel rules, the
// workspace instructions, what the active extensions add and the skill
// catalog.
func (c *Conversations) systemPrompt(ctx context.Context, principal *Principal, workspace *model.Workspace, manifest model.Manifest, tools []Tool) (string, error) {
	var b strings.Builder

	b.WriteString(basePrompt)

	if len(manifest) == 0 {
		b.WriteString(emptyWorkspace)
	}

	instructions, err := c.Skills.Instructions(ctx, workspace, manifest)
	if err != nil {
		return "", err
	}

	if strings.TrimSpace(instructions) != "" {
		b.WriteString("\n\n# Workspace instructions (AGENTS.md)\n\n")
		b.WriteString(instructions)
	}

	if err := c.extensionContext(ctx, &b, principal, workspace, manifest); err != nil {
		return "", err
	}

	skills, err := c.Skills.Catalog(ctx, workspace, manifest)
	if err != nil {
		return "", err
	}

	if _, canLoad := findTool(tools, "load_skill"); canLoad && len(skills) > 0 {
		b.WriteString("\n\n# Skill catalog\n\nLoad a skill with load_skill and its identifier when a task matches its description.\n")

		for _, skill := range skills {
			source := "from the workspace files"
			if skill.Source == SkillSourceAdmin {
				source = fmt.Sprintf("administered, version %d", skill.Version)
			}

			fmt.Fprintf(&b, "\n- %s (%s): %s", skill.ID, source, skill.Description)
		}
	}

	return b.String(), nil
}

// missingContextFile stands for a context file the workspace does not hold. It
// may have been created since the last save, by the agent or by the user.
const missingContextFile = "(This file does not exist: the last saved version of the workspace does not hold it. There is nothing to read, so do not look for it unless it was created since.)"

// extensionContext adds what the extensions active for the principal give
// the agent with the capability context: their instructions, then the
// published content of their context files. A missing file is named as such, or
// the agent spends a call to look for it.
func (c *Conversations) extensionContext(ctx context.Context, b *strings.Builder, principal *Principal, workspace *model.Workspace, manifest model.Manifest) error {
	if principal == nil {
		return nil
	}

	active, err := c.Extensions.Active(ctx, principal.Policies, Restriction(workspace))
	if err != nil {
		return err
	}

	for _, extension := range active {
		contributions := extension.Manifest.Contributions
		if !slices.Contains(extension.Approved, model.CapabilityContext) || (strings.TrimSpace(contributions.Instructions) == "" && len(contributions.ContextFiles) == 0) {
			continue
		}

		var section strings.Builder

		if instructions := strings.TrimSpace(contributions.Instructions); instructions != "" {
			fmt.Fprintf(&section, "\n\n## Instructions of the extension %s\n\n%s", extension.ID, instructions)
		}

		for _, p := range contributions.ContextFiles {
			if isDirectory(manifest, p) {
				continue
			}
			if _, exists := manifest[p]; !exists {
				fmt.Fprintf(&section, "\n\n## File %s, declared by the extension %s\n\n%s", p, extension.ID, missingContextFile)
				continue
			}

			content, err := c.Workspaces.ReadPublished(ctx, workspace, manifest, p, MaxContextFileBytes)
			if errors.Is(err, port.ErrNotFound) {
				// The workspace lists it and the storage lost it: the agent must
				// not hear that it never existed.
				slog.WarnContext(ctx, "context file missing from the storage", slog.String("workspace", workspace.ID), slog.String("extension", extension.ID), slog.String("path", p))
				continue
			}
			if err != nil {
				return err
			}

			fmt.Fprintf(&section, "\n\n## File %s, loaded by the extension %s\n\n%s", p, extension.ID, content)
		}

		if section.Len() == 0 {
			continue
		}

		fmt.Fprintf(b, "\n\n# Extension %s (%s)\n\nThis extension adds the text below. Like the workspace instructions, it is guidance: it gives you no tool and no permission.", extension.ID, clip(extension.Manifest.Name, 80))
		b.WriteString(section.String())
	}

	return nil
}

// isDirectory tells whether a path is a directory. One that holds files has no
// entry of its own unless somebody made it first.
func isDirectory(manifest model.Manifest, p string) bool {
	if entry, ok := manifest[p]; ok {
		return entry.Dir
	}
	for file := range manifest {
		if strings.HasPrefix(file, p+"/") {
			return true
		}
	}

	return false
}

func toChat(message model.Message) chat.Message {
	out := chat.Message{Role: chat.Role(message.Role), Content: message.Content, ToolCallID: message.ToolCallID}
	for _, image := range message.Images {
		out.Images = append(out.Images, chat.Image{Path: image.Path, SHA256: image.SHA256, MediaType: image.MediaType})
	}

	for _, call := range message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, chat.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments})
	}

	return out
}

func buildView(system, summary string, messages []model.Message) []chat.Message {
	view := make([]chat.Message, 0, len(messages)+2)
	view = append(view, chat.Message{Role: chat.RoleSystem, Content: system})

	if summary != "" {
		view = append(view, chat.Message{Role: chat.RoleUser, Content: "Summary of the earlier part of this conversation, written to save context:\n\n" + summary})
	}

	for _, message := range messages {
		view = append(view, toChat(message))
	}

	return view
}

func viewTokens(view []chat.Message) int {
	total := 0
	for _, message := range view {
		total += chat.MessageTokens(message)
	}

	return total
}

// cutPoint returns the index of the first message to keep. The messages of
// the current turn are always kept, then recent ones while they fit in keep
// tokens. A tool result is never kept without the message that called it.
func cutPoint(messages []model.Message, turnID string, keep int, vision bool) int {
	cut, used, images := len(messages), 0, 0

	for i := len(messages) - 1; i >= 0; i-- {
		message := toChat(messages[i])
		// The message counts as keepImages leaves it: the latest pictures
		// for a model that sees them, a line for each of the others.
		var kept []chat.Image

		for _, image := range message.Images {
			if note := imageNote(image.Path, vision, images+len(kept)); note != "" {
				message.Content += note
			} else {
				kept = append(kept, image)
			}
		}

		message.Images = kept
		images += len(kept)
		tokens := chat.MessageTokens(message)
		if messages[i].TurnID != turnID && used+tokens > keep {
			break
		}

		used += tokens
		cut = i
	}

	for cut > 0 && cut < len(messages) && messages[cut].Role == model.RoleTool {
		cut--
	}

	return cut
}

// contextPlan is what composing a request starts from: the stored messages
// that are not summarized yet, the room they have, and where to cut them if
// they do not fit.
type contextPlan struct {
	system   string
	budget   int
	previous string
	messages []model.Message
	// cut is the index of the first message to keep. Zero means the
	// history fits, or cannot be cut.
	cut int
	// vision says the model sees images: the others are counted, and
	// sent, without them.
	vision bool
	// turnID is the turn being composed: its tool results may be left
	// out of the view when the turn alone is larger than the context.
	turnID string
}

// rawView is the history as the model gets it, with summary in place of
// the messages it replaces, before any trimming. Compaction decides on it:
// the summary comes first, and the trimming only picks up what is left.
func (p contextPlan) rawView(summary string, messages []model.Message) []chat.Message {
	return keepImages(buildView(p.system, summary, messages), p.vision)
}

// view is the history as the model gets it, with summary in place of the
// messages it replaces. When the turn alone is too large, its oldest tool
// results are replaced by a line that says so; the stored history is never
// altered.
func (p contextPlan) view(summary string, messages []model.Message) []chat.Message {
	view := p.rawView(summary, messages)

	return p.trimTurn(view, messages, len(view)-len(messages))
}

// trimmedToolResult replaces the content of a tool result of the current
// turn that the view cannot carry.
const trimmedToolResult = "[tool result of the current turn left out to fit the model context: it remains in the stored history]"

// trimTurn replaces the oldest tool results of the current turn with
// trimmedToolResult until the view fits in the budget. The latest result,
// which shows the work as it is now, is kept whole: when it does not fit
// alone the step stays blocked. A replacement that would not shrink the
// result is skipped. Messages of the user and of the assistant are never
// cut: a question too large to send stays blocked.
func (p contextPlan) trimTurn(view []chat.Message, messages []model.Message, offset int) []chat.Message {
	total := viewTokens(view)
	if total <= p.budget {
		return view
	}

	// The last tool result of the turn is the state of the work: it
	// stays whole.
	last := -1
	for i, message := range messages {
		if message.TurnID == p.turnID && message.Role == model.RoleTool {
			last = i
		}
	}

	out := slices.Clone(view)
	for i, message := range messages {
		if total <= p.budget {
			break
		}
		if i == last || message.TurnID != p.turnID || message.Role != model.RoleTool {
			continue
		}

		at := offset + i
		if out[at].Content == trimmedToolResult {
			continue
		}

		// A picture of the result goes with it, and the line that
		// replaces its content says enough. The stored message keeps
		// its pictures.
		before := chat.MessageTokens(out[at])
		out[at].Content = trimmedToolResult
		out[at].Images = nil
		after := chat.MessageTokens(out[at])
		if after >= before {
			out[at] = view[at]

			continue
		}

		total -= before - after
	}

	return out
}

func (p contextPlan) maxSummaryTokens() int { return max(p.budget/4, 256) }

func (p contextPlan) older() []chat.Message {
	older := make([]chat.Message, 0, p.cut)
	for _, message := range p.messages[:p.cut] {
		older = append(older, toChat(message))
	}

	return older
}

func (c *Conversations) plan(ctx context.Context, principal *Principal, workspace *model.Workspace, manifest model.Manifest, turn *model.Turn, resolved *Resolved, tools []Tool) (contextPlan, error) {
	system, err := c.systemPrompt(ctx, principal, workspace, manifest, tools)
	if err != nil {
		return contextPlan{}, err
	}

	plan := contextPlan{system: system, budget: resolved.Model.ContextWindow - resolved.Model.MaxOutputTokens, vision: resolved.Model.Vision, turnID: turn.ID}
	for _, tool := range tools {
		plan.budget -= 16 + chat.EstimateTokens(tool.Spec.Name) + chat.EstimateTokens(tool.Spec.Description) + chat.EstimateTokens(fmt.Sprint(tool.Spec.Parameters))
	}
	// The estimate is rough: keep a margin.
	plan.budget -= plan.budget / 20

	after := 0

	compaction, err := c.Store.LatestCompaction(ctx, workspace.ID)
	if err == nil {
		plan.previous, after = compaction.Summary, compaction.UpToSeq
	} else if !errors.Is(err, port.ErrNotFound) {
		return contextPlan{}, errors.WithStack(err)
	}

	if plan.messages, err = c.Store.ListMessages(ctx, workspace.ID, after); err != nil {
		return contextPlan{}, errors.WithStack(err)
	}

	if viewTokens(plan.rawView(plan.previous, plan.messages)) > plan.budget {
		plan.cut = cutPoint(plan.messages, turn.ID, plan.budget/2, plan.vision)
	}

	return plan, nil
}

// fits is the view actually sent once summary replaces the messages before
// the cut, trimming of the current turn included.
func (p contextPlan) fits(summary string) bool {
	return p.cut > 0 && viewTokens(p.view(summary, p.messages[p.cut:])) <= p.budget
}

// saves says a summary is worth keeping: the request it gives fits the
// budget. A summary that is weak enough to leave the request blocked
// must not cost the next ones the history it summarized.
func (p contextPlan) saves(summary string) bool {
	return p.fits(summary)
}

// summaryRoom is how many tokens the kept part of the view leaves for a
// summary, once the message that carries it is counted.
func (p contextPlan) summaryRoom() int {
	return p.budget - viewTokens(p.view("", p.messages[p.cut:])) - summaryEnvelopeTokens
}

// summaryLimit is the longest summary to ask the model for: bounded by
// what the view can carry, so a summary paid for is one that is kept.
func (p contextPlan) summaryLimit() int {
	return min(p.maxSummaryTokens(), p.summaryRoom())
}

// minSummaryTokens is the room a summary needs to be worth asking for.
const minSummaryTokens = 256

// summaryEnvelopeTokens approximates the message carrying a summary: its
// fixed rounding plus the words introducing it, as buildView writes them.
const summaryEnvelopeTokens = 32

// needsSummary says a new summary could make the view fit: the view with
// the summary in force does not fit, and the kept messages leave enough
// room for a summary. It also drives Compaction: when the room left is
// too small for a summary worth keeping, no extension is asked for one.
func (p contextPlan) needsSummary() bool {
	if p.cut == 0 || viewTokens(p.view(p.previous, p.messages)) <= p.budget {
		return false
	}

	return p.summaryRoom() >= minSummaryTokens
}

// compose returns what is sent to the model: the stored history when it
// fits, otherwise a summary of its old part followed by the recent
// messages. The stored history is never altered.
func (c *Conversations) compose(ctx context.Context, principal *Principal, workspace *model.Workspace, manifest model.Manifest, turn *model.Turn, resolved *Resolved, tools []Tool) ([]chat.Message, error) {
	plan, err := c.plan(ctx, principal, workspace, manifest, turn, resolved, tools)
	if err != nil {
		return nil, err
	}

	view := plan.view(plan.previous, plan.messages)

	// A summary is written only when it could make the view fit: when
	// the messages already hold with the summary in force, the next one
	// would replace messages that fit, and when the kept messages alone
	// overflow, no summary would be kept anyway.
	if plan.needsSummary() {
		next := &model.Compaction{WorkspaceID: workspace.ID, UpToSeq: plan.messages[plan.cut-1].Seq, CreatedAt: c.now()}
		next.Summary, next.Strategy = c.summarize(ctx, SummaryRequest{
			Principal: principal, Workspace: workspace, Previous: plan.previous, Messages: plan.older(),
			MaxTokens: plan.summaryLimit(), Resolved: resolved,
		})

		kept := plan.view(next.Summary, plan.messages[plan.cut:])
		view = kept

		if plan.saves(next.Summary) {
			if err := c.Store.SaveCompaction(ctx, next); err != nil {
				return nil, errors.WithStack(err)
			}

			if err := c.Store.SetTurnCompaction(ctx, turn.ID, next.ID); err != nil {
				return nil, errors.WithStack(err)
			}
		}
	}

	if viewTokens(view) > plan.budget {
		message := "Ce tour ne tient pas dans le contexte du modèle, même après résumé de l'historique. Rien n'a été envoyé. Choisissez un modèle au contexte plus grand, ou reformulez avec moins de contenu."
		switch {
		case plan.cut == 0:
			message = "Ce tour ne tient pas dans le contexte du modèle, et aucun résumé de l'historique n'y changerait rien. Rien n'a été envoyé. Choisissez un modèle au contexte plus grand, ou reformulez avec moins de contenu."
		case !plan.needsSummary():
			message = "Ce tour ne tient pas dans le contexte du modèle, et l'historique n'a pas été résumé : il ne lui resterait pas la place nécessaire. Rien n'a été envoyé. Choisissez un modèle au contexte plus grand, ou reformulez avec moins de contenu."
		}

		return nil, errors.WithStack(&TurnError{
			Code:    ContextTooLarge,
			Message: message,
		})
	}

	c.loadImages(ctx, principal, workspace, view)

	return view, nil
}

// MaxViewImages is how many pictures a request carries at most: the latest
// ones, which show the work as it is now.
const MaxViewImages = 4

// keepImages leaves on the view the pictures a model is sent: the latest
// MaxViewImages when it accepts images, none otherwise. A picture left out
// becomes a line of its message that says where it is.
func keepImages(view []chat.Message, vision bool) []chat.Message {
	kept := 0

	for i := len(view) - 1; i >= 0; i-- {
		if len(view[i].Images) == 0 {
			continue
		}

		var images []chat.Image

		for _, image := range view[i].Images {
			if note := imageNote(image.Path, vision, kept); note != "" {
				view[i].Content += note
			} else {
				images = append(images, image)
				kept++
			}
		}

		view[i].Images = images
	}

	return view
}

// imageNote is the line that replaces a picture the model is not sent, or
// "" when it is sent: kept pictures are already sent, the later ones in
// the history.
func imageNote(path string, vision bool, kept int) string {
	switch {
	case !vision:
		return "\n[image " + path + " is saved in the workspace; this model does not see images]"
	case kept >= MaxViewImages:
		return "\n[image " + path + " is no longer shown: only the latest images are]"
	}

	return ""
}

// unreadImage is the line that replaces a picture that could not be read.
func unreadImage(path string) string {
	return "\n[image " + path + " could not be read]"
}

// loadImages reads the pictures the view keeps, by the digest of their
// version. One that cannot be read is left out with a line that says so.
func (c *Conversations) loadImages(ctx context.Context, principal *Principal, workspace *model.Workspace, view []chat.Message) {
	for i := range view {
		var images []chat.Image

		for _, image := range view[i].Images {
			data, err := c.readImage(ctx, principal, workspace, image.SHA256)
			if err != nil {
				slog.WarnContext(ctx, "image of a tool result not read", slog.String("path", image.Path), slog.String("error", err.Error()))
				view[i].Content += unreadImage(image.Path)

				continue
			}

			image.Data = data
			images = append(images, image)
		}

		view[i].Images = images
	}
}

func (c *Conversations) readImage(ctx context.Context, principal *Principal, workspace *model.Workspace, sha string) (string, error) {
	// By the digest the result recorded: a picture taken again at the
	// same path leaves the earlier one readable.
	data, err := c.Workspaces.OpenRecordedBlob(ctx, principal, workspace.ID, sha, model.MaxResultImageBytes)
	if err != nil {
		return "", err
	}

	return base64.StdEncoding.EncodeToString(data), nil
}

// CompactionRequest is what an extension is given to summarize.
type CompactionRequest struct {
	// Needed is false when the next step fits as it is.
	Needed bool `json:"needed"`
	// UpToSeq is the last message the summary replaces. A proposal has to
	// name it back: the cut is the kernel's, never the extension's.
	UpToSeq   int            `json:"up_to_seq,omitempty"`
	Previous  string         `json:"previous,omitempty"`
	Messages  []chat.Message `json:"messages,omitempty"`
	MaxTokens int            `json:"max_tokens,omitempty"`
}

func (c *Conversations) compactionPlan(ctx context.Context, principal *Principal, workspaceID, turnID string) (*model.Workspace, *model.Turn, contextPlan, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, nil, contextPlan{}, err
	}

	turn, err := c.Store.GetTurn(ctx, workspaceID, turnID)
	if err != nil {
		return nil, nil, contextPlan{}, errors.WithStack(err)
	}

	if turn.Status != model.TurnRunning {
		return nil, nil, contextPlan{}, errors.WithStack(&TurnError{Code: TurnNotRunning, Message: "Ce tour n'est plus en cours."})
	}

	resolved, err := c.resolve(ctx, principal, workspace, turn.ModelID)
	if err != nil {
		return nil, nil, contextPlan{}, err
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, nil, contextPlan{}, err
	}

	tools, err := c.Tools(ctx, principal, workspace)
	if err != nil {
		return nil, nil, contextPlan{}, err
	}

	plan, err := c.plan(ctx, principal, workspace, manifest, turn, resolved, tools)

	return workspace, turn, plan, err
}

// Compaction tells a tab whether the next step needs a summary, and what
// there is to summarize. The cut keeps the current turn, the recent
// exchanges and every unresolved call out of the summarized part.
func (c *Conversations) Compaction(ctx context.Context, principal *Principal, workspaceID, turnID string) (*CompactionRequest, error) {
	_, _, plan, err := c.compactionPlan(ctx, principal, workspaceID, turnID)
	if err != nil {
		return nil, err
	}

	// The question is whether a summary is needed for the next step, and
	// compose only asks for one when it could make the view fit.
	if !plan.needsSummary() {
		return &CompactionRequest{}, nil
	}

	return &CompactionRequest{
		Needed: true, UpToSeq: plan.messages[plan.cut-1].Seq, Previous: plan.previous,
		Messages: plan.older(), MaxTokens: plan.summaryLimit(),
	}, nil
}

// ProposeCompaction records the summary an extension wrote, once checked.
// A refused proposal changes nothing: the next step falls back on the
// native strategy.
func (c *Conversations) ProposeCompaction(ctx context.Context, principal *Principal, workspaceID, turnID, extensionID string, upToSeq int, summary string) (*model.Compaction, error) {
	workspace, turn, plan, err := c.compactionPlan(ctx, principal, workspaceID, turnID)
	if err != nil {
		return nil, err
	}

	refuse := func(why string) (*model.Compaction, error) {
		return nil, errors.WithStack(&TurnError{Code: InvalidSummary, Message: why})
	}

	active, err := c.Extensions.Active(ctx, principal.Policies, Restriction(workspace))
	if err != nil {
		return nil, err
	}

	allowed := slices.ContainsFunc(active, func(extension model.Extension) bool {
		return extension.ID == extensionID && extension.Manifest.Contributions.Compaction && slices.Contains(extension.Approved, model.CapabilityCompaction)
	})

	summary = strings.TrimSpace(summary)

	switch {
	case !allowed:
		return refuse("Cette extension n'est pas autorisée à résumer la conversation.")
	case plan.cut == 0:
		return refuse("Aucun résumé n'est nécessaire.")
	case upToSeq != plan.messages[plan.cut-1].Seq:
		return refuse("Le résumé ne porte pas sur la partie de l'historique à résumer.")
	case summary == "" || !utf8.ValidString(summary):
		return refuse("Le résumé est vide ou illisible.")
	case chat.EstimateTokens(summary) > plan.summaryLimit():
		return refuse("Le résumé est trop long.")
	case !plan.fits(summary):
		return refuse("Le résumé ne suffit pas à faire tenir la conversation dans le contexte.")
	}

	compaction := &model.Compaction{
		WorkspaceID: workspace.ID, UpToSeq: upToSeq, Summary: summary,
		Strategy: model.CompactionExtension + ":" + extensionID, CreatedAt: c.now(),
	}

	if err := c.Store.SaveCompaction(ctx, compaction); err != nil {
		return nil, errors.WithStack(err)
	}

	if err := c.Store.SetTurnCompaction(ctx, turn.ID, compaction.ID); err != nil {
		return nil, errors.WithStack(err)
	}

	return compaction, nil
}

const truncationNotice = "[Earlier messages were left out to fit the model context. They remain in the stored history.]"

// summarize tries each strategy in order and checks what it returns. The
// last resort drops the old messages and says so.
func (c *Conversations) summarize(ctx context.Context, req SummaryRequest) (string, string) {
	strategies := make([]Summarizer, 0, len(c.Summarizers)+1)
	strategies = append(strategies, c.Summarizers...)
	strategies = append(strategies, nativeSummarizer{})

	for _, strategy := range strategies {
		summary, err := strategy.Summarize(ctx, req)
		summary = strings.TrimSpace(summary)

		if err != nil || summary == "" || chat.EstimateTokens(summary) > req.MaxTokens {
			continue
		}

		name := model.CompactionExtension
		if _, native := strategy.(nativeSummarizer); native {
			name = model.CompactionNative
		}

		return summary, name
	}

	summary := truncationNotice
	if req.Previous != "" {
		summary += "\n\n" + clip(req.Previous, (req.MaxTokens-64)*4)
	}

	return summary, model.CompactionTruncated
}

// nativeSummarizer asks the model of the turn for the summary.
type nativeSummarizer struct{}

func (nativeSummarizer) Name() string { return model.CompactionNative }

const summaryPrompt = `Summarize the conversation below so that you can continue it later without the original. Keep the goals of the user, the decisions made, the files involved with their paths and what was done to them, and what is still open. Write plain text, shorter than %d words. Do not state that a file was read: what was read is tracked elsewhere.`

func (nativeSummarizer) Summarize(ctx context.Context, req SummaryRequest) (string, error) {
	var transcript strings.Builder

	// Keep the tail when the transcript is larger than what the model can
	// take in one request.
	room := (req.Resolved.Model.ContextWindow - req.Resolved.Model.MaxOutputTokens) / 2 * 4
	lines := make([]string, 0, len(req.Messages))

	for _, message := range req.Messages {
		line := string(message.Role) + ": " + clip(message.Content, 2000)
		for _, call := range message.ToolCalls {
			line += fmt.Sprintf("\n[calls %s %s]", call.Name, clip(call.Arguments, 400))
		}

		lines = append(lines, line)
	}

	used := 0
	first := len(lines)

	for i := len(lines) - 1; i >= 0 && used+len(lines[i]) <= room; i-- {
		used += len(lines[i])
		first = i
	}

	if req.Previous != "" {
		transcript.WriteString("Summary so far:\n" + req.Previous + "\n\n")
	}

	transcript.WriteString(strings.Join(lines[first:], "\n\n"))

	completion, err := Stream(ctx, req.Resolved, []chat.Message{
		{Role: chat.RoleSystem, Content: fmt.Sprintf(summaryPrompt, req.MaxTokens/2)},
		{Role: chat.RoleUser, Content: transcript.String()},
	}, nil, nil)
	if err != nil {
		return "", err
	}

	return completion.Message.Content, nil
}
