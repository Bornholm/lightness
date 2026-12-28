package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

// TurnCode names why an operation on a turn was refused.
type TurnCode string

const (
	TurnInProgress      TurnCode = "turn_in_progress"
	TurnNotRunning      TurnCode = "turn_not_running"
	ToolResultsMissing  TurnCode = "tool_results_missing"
	ModelRequired       TurnCode = "model_required"
	ContextTooLarge     TurnCode = "context_too_large"
	UnknownToolCall     TurnCode = "unknown_tool_call"
	WrongToolSide       TurnCode = "wrong_tool_side"
	ProviderUnavailable TurnCode = "provider_error"
	// WaitingInteraction means the turn waits for an answer of the user.
	WaitingInteraction TurnCode = "waiting_interaction"
	// InteractionClosed means the request was answered or cancelled
	// already, and InvalidResponse that an answer does not match what
	// was asked.
	InteractionClosed TurnCode = "interaction_closed"
	InvalidResponse   TurnCode = "invalid_response"
	// ConfirmationRequired means the user has to agree before the tool
	// runs.
	ConfirmationRequired TurnCode = "confirmation_required"
	// InvalidSummary means the summary an extension proposed was refused.
	InvalidSummary TurnCode = "invalid_summary"
	// NothingToDo means a command of the conversation has nothing to act
	// on: nothing to forget, nothing to summarize.
	NothingToDo TurnCode = "nothing_to_do"
	// UnknownCommand means no command of the conversation has the name
	// typed.
	UnknownCommand TurnCode = "unknown_command"
	// CommandSends means the command is typed in the conversation, not
	// run apart.
	CommandSends TurnCode = "command_sends"
	// InvalidRewind means the message to replace is not one of the user.
	InvalidRewind TurnCode = "invalid_rewind"
	// CommandFailed means the tool of a command of a plugin failed.
	CommandFailed TurnCode = "command_failed"
	// NoModelForObjects means no model the user has may read what they turn
	// on.
	NoModelForObjects TurnCode = "no_model_for_objects"
)

// TurnError is a refused operation on a turn.
type TurnError struct {
	Code TurnCode
	// Message explains the refusal to the user.
	Message string
}

func (e *TurnError) Error() string { return string(e.Code) + ": " + e.Message }

const (
	maxUserMessageBytes = 256 << 10
	maxToolResultBytes  = 96 << 10
)

// Conversations runs the turns of the workspaces. The browser drives a turn
// step by step; the server keeps the history and decides what the model is
// sent and which tools it may call.
type Conversations struct {
	// steps holds the steps under way.
	steps stepRuns

	Store      port.ConversationStore
	Workspaces *Workspaces
	LLM        *LLM
	Skills     *Skills
	// Extensions gives the Web extensions a principal runs. It may be
	// nil: there are none then.
	Extensions *Extensions
	// ServerTools are the tools of the kernel that run on the server,
	// Remote the tools of the server plugins and MCP those of the remote
	// MCP servers. Remote and MCP may be nil.
	ServerTools []ServerTool
	Remote      RemoteTools
	// Objects gives the tools of the plugins the objects they work on. May
	// be nil: a tool that needs one is not offered then.
	Objects *PluginObjects
	// Instance are the server tools of the instance itself, such as
	// render.pdf. It may be nil. Their namespaces hide those of the
	// plugins and MCP servers.
	Instance InstanceTools
	// Audit records the calls of the commands of the plugins. May be nil.
	Audit port.AuditStore
	MCP   *MCP
	// Modules is the catalogue of WebAssembly modules added to the shell
	// as commands. It may be nil.
	Modules *ShellModules
	// CommandTaken tells whether a name is a command of the shell itself:
	// a source of server tools by that name is not offered to the shell.
	CommandTaken func(name string) bool
	// BaseCommands lists the commands of the shell itself, for the
	// description of shell_exec. Nil, the description stays general.
	BaseCommands func() []string
	// Summarizers are tried in order before the native strategy.
	Summarizers []Summarizer
	Now         func() time.Time
}

func (c *Conversations) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}

	return time.Now()
}

// ShellModuleView is a module of the catalogue as the page needs it: its
// command, and the digest it fetches the code by, and those of its base.
type ShellModuleView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	SHA256      string `json:"sha256"`
	BasePath    string `json:"base_path,omitempty"`
	BaseSHA256  string `json:"base_sha256,omitempty"`
	// CollectionsKind and CollectionsPath say which collections the module
	// reads; the server lists in Collections those the principal may read.
	CollectionsKind string                 `json:"-"`
	CollectionsPath string                 `json:"-"`
	Collections     []ModuleCollectionView `json:"collections,omitempty"`
}

// ModuleCollectionView is a collection the shell mounts for a module: the
// directory where it goes, and the digest of its archive.
type ModuleCollectionView struct {
	Key    string `json:"key"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	// URL is where the page fetches the archive.
	URL string `json:"url"`
}

// SessionView is everything a tab needs to open a workspace.
type SessionView struct {
	Workspace *model.Workspace  `json:"-"`
	Manifest  model.Manifest    `json:"manifest"`
	Messages  []model.Message   `json:"-"`
	Turn      *model.Turn       `json:"-"`
	State     *model.AgentState `json:"-"`
	Tools     []Tool            `json:"tools"`
	Sandbox   SandboxConfig     `json:"sandbox"`
	// ObjectsView holds the models too: the objects narrow them.
	*ObjectsView
	Skills []SkillEntry `json:"skills"`
	Limits model.Limits `json:"limits"`
	// Extensions are the Web extensions the tab runs, and Interactions
	// every request shown in the conversation, answered or not.
	Extensions   []ExtensionView     `json:"extensions"`
	Interactions []model.Interaction `json:"-"`
	// ShellCommands are the commands of server tools the shell offers.
	ShellCommands []string `json:"shell_commands"`
	// ShellModules are the WebAssembly modules the page adds to the shell
	// as commands.
	ShellModules []ShellModuleView `json:"shell_modules"`
	// Connections are the MCP servers whose tools wait for a credential of
	// the user, for the tab to say so.
	Connections []MCPConnectionNeeded `json:"mcp_connections"`
	// Marks are where the user reset or compacted the conversation.
	Marks []Mark `json:"-"`
	// Commands are the commands of the conversation the server expands.
	Commands []CommandEntry `json:"-"`
}

// Session returns the state of a workspace for a tab that opens it. A turn
// left running by a tab that is gone becomes interrupted: the server never
// resumes a turn on its own.
func (c *Conversations) Session(ctx context.Context, principal *Principal, workspaceID, holder string) (*SessionView, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	tools, err := c.Tools(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	extensions, err := c.Extensions.Active(ctx, principal.Policies, Restriction(workspace))
	if err != nil {
		return nil, err
	}

	commands, err := c.shellCommands(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	connections, err := c.connectionsNeeded(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	sandbox := Sandbox(principal.Policies, Restriction(workspace))
	view := &SessionView{
		Connections:   connections,
		Workspace:     workspace,
		Manifest:      manifest,
		Tools:         tools,
		Sandbox:       sandbox,
		Limits:        principal.Policies.Limits(),
		Extensions:    viewExtensions(extensions),
		ShellCommands: make([]string, 0, len(commands)),
	}

	for _, command := range commands {
		view.ShellCommands = append(view.ShellCommands, command.Name)
	}

	modules, err := c.shellModules(ctx, principal, workspace, commands)
	if err != nil {
		return nil, err
	}

	view.ShellModules = make([]ShellModuleView, 0, len(modules))
	for _, module := range modules {
		view.ShellModules = append(view.ShellModules, ShellModuleView{
			Name: module.Name, Description: module.Description, SHA256: module.SHA256, BasePath: module.BasePath, BaseSHA256: module.BaseSHA256,
			CollectionsKind: module.CollectionsKind, CollectionsPath: module.CollectionsPath,
		})
	}

	// The right to a server tool in the shell is its own: the command it
	// becomes does not have to be in the allow list of shell commands.
	// The deny list still wins.
	if len(view.Sandbox.Allow) > 0 {
		view.Sandbox.Allow = append(slices.Clone(view.Sandbox.Allow), view.ShellCommands...)
	}

	turn, err := c.Store.LastTurn(ctx, workspaceID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}

	if err == nil {
		view.Turn = turn

		alive := workspace.LeaseHolder == turn.Holder && workspace.LeaseSeenAt.After(c.now().Add(-c.Workspaces.leaseTTL()))
		if turn.Status.Open() && (turn.Holder == holder || !alive) {
			// The tab asking is starting up: whatever loop drove this
			// turn is gone, even if it had the same name. A turn that
			// waits for the user is not driven by a loop: it stays
			// open, and only the calls its loop left behind are closed.
			// A step still under way, or whose answer no page received,
			// is no loop either: the tab takes the turn on.
			switch {
			case turn.Status == model.TurnWaitingInteraction:
				err = c.settle(ctx, turn)
			case holder != "" && c.steps.takeable(turn.ID):
				err = c.takeTurn(ctx, principal, turn, holder)
			default:
				err = c.interrupt(ctx, turn)
			}

			if err != nil {
				return nil, err
			}
		}
	}

	if view.Interactions, err = c.Store.ListInteractions(ctx, workspaceID); err != nil {
		return nil, errors.WithStack(err)
	}

	if view.Messages, err = c.Store.ListMessages(ctx, workspaceID, 0); err != nil {
		return nil, errors.WithStack(err)
	}

	if view.State, err = c.Store.GetAgentState(ctx, workspaceID); err != nil {
		return nil, errors.WithStack(err)
	}

	if view.Marks, err = c.marks(ctx, workspaceID); err != nil {
		return nil, err
	}

	if view.Commands, err = c.chatCommands(ctx, principal, workspace, manifest); err != nil {
		return nil, err
	}

	if view.ObjectsView, err = c.objectsView(ctx, principal, workspace); err != nil {
		return nil, err
	}

	if view.Skills, err = c.Skills.Catalog(ctx, workspace, manifest); err != nil {
		return nil, err
	}

	return view, nil
}

// takeTurn gives a turn whose step goes on without a page to the tab that
// opens. The tab needs the write lease, to publish what the calls change: it
// gets it here, so that no other tab gets it in between.
func (c *Conversations) takeTurn(ctx context.Context, principal *Principal, turn *model.Turn, holder string) error {
	lease, err := c.Workspaces.AcquireLease(ctx, principal, turn.WorkspaceID, holder, false)
	if err != nil {
		return err
	}

	// Another tab writes: the one that drove the turn woke up, or one that
	// opened at the same moment takes it on. The turn is theirs. This tab
	// gets it by taking the lease over, which opens the workspace again.
	if !lease.Writer {
		return nil
	}

	// The store first: when it fails, the tab of before keeps the turn.
	if err := c.Store.SetTurnHolder(ctx, turn.ID, holder); err != nil {
		return errors.WithStack(err)
	}

	turn.Holder = holder

	if !c.steps.take(turn.ID, holder) {
		return c.interrupt(ctx, turn)
	}

	return nil
}

// StartTurn opens a turn with the user's message. The model is the one
// selected in the workspace, checked now: the turn keeps it to its end. A
// command, "/name arguments", becomes the text it stands for; the message
// keeps what was typed.
//
// rewind, when above 0, is the sequence number of a user message the new one
// replaces: that message and all that follows are removed from the
// conversation first. The files stay as they are.
func (c *Conversations) StartTurn(ctx context.Context, principal *Principal, workspaceID, holder, content string, command bool, rewind int) (*model.Turn, *model.Message, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, nil, err
	}

	if strings.TrimSpace(content) == "" || len(content) > maxUserMessageBytes {
		return nil, nil, errors.Wrap(port.ErrInvalid, "message")
	}

	if workspace.ModelID == "" {
		return nil, nil, errors.WithStack(&TurnError{Code: ModelRequired, Message: "Choisissez un modèle avant d'envoyer un message."})
	}

	resolved, err := c.resolve(ctx, principal, workspace, workspace.ModelID)
	if err != nil {
		return nil, nil, err
	}

	// The message to replace is checked before a command of a plugin runs
	// its tool; the transaction checks it again.
	if rewind > 0 {
		if err := c.checkRewind(ctx, workspace.ID, rewind); err != nil {
			return nil, nil, err
		}
	}

	typed := ""
	var uses []model.ObjectUse

	if command {
		typed = strings.TrimSpace(content)

		// A command of a plugin runs its tool here: everything that would
		// refuse the turn is checked before.
		if err := c.idle(ctx, workspace.ID); err != nil {
			return nil, nil, err
		}

		if content, uses, err = c.expandCommand(ctx, principal, workspace, typed); err != nil {
			return nil, nil, err
		}

		if len(content) > maxUserMessageBytes {
			return nil, nil, errors.WithStack(&TurnError{Code: CommandFailed, Message: "/" + strings.TrimPrefix(strings.Fields(typed)[0], "/") + " a rendu un texte trop long pour un message."})
		}
	}

	now := c.now()
	turn := &model.Turn{
		WorkspaceID: workspace.ID, Status: model.TurnRunning, ModelID: resolved.Model.ID, ProviderID: resolved.Provider.ID,
		Holder: holder, StartedAt: now,
	}
	message := &model.Message{Role: model.RoleUser, Content: content, Command: typed, CreatedAt: now, Uses: uses}

	if rewind > 0 {
		err = c.Store.RewindAndCreateTurn(ctx, turn, message, rewind)
	} else {
		err = c.Store.CreateTurn(ctx, turn, message)
	}

	if errors.Is(err, port.ErrInvalid) && rewind > 0 {
		return nil, nil, errors.WithStack(&TurnError{Code: InvalidRewind, Message: invalidRewindMessage})
	}
	if errors.Is(err, port.ErrConflict) {
		return nil, nil, errors.WithStack(&TurnError{Code: TurnInProgress, Message: "Un tour est déjà en cours dans ce workspace."})
	}
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	c.Workspaces.Onboarding.Did(ctx, principal.User.ID, model.OnboardingMessage)

	return turn, message, nil
}

// turnMessages returns the messages of a turn, in order.
func (c *Conversations) turnMessages(ctx context.Context, turn *model.Turn) ([]model.Message, error) {
	all, err := c.Store.ListMessages(ctx, turn.WorkspaceID, 0)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	messages := make([]model.Message, 0, 16)
	for _, message := range all {
		if message.TurnID == turn.ID {
			messages = append(messages, message)
		}
	}

	return messages, nil
}

// resultID is the identifier of the result of a call. It is derived from the
// call, so a result can be recorded only once.
func resultID(turnID string, assistantSeq int, callID string) string {
	return turnID + "/" + strconv.Itoa(assistantSeq) + "/" + callID
}

// pendingCall is a call without a result yet.
type pendingCall struct {
	Assistant model.Message
	Call      model.ToolCallRecord
}

// pending returns the calls of the last assistant message that have no
// result.
func pending(messages []model.Message) []pendingCall {
	last := -1
	for i, message := range messages {
		if message.Role == model.RoleAssistant {
			last = i
		}
	}
	if last < 0 {
		return nil
	}

	answered := map[string]bool{}
	for _, message := range messages[last+1:] {
		if message.Role == model.RoleTool {
			answered[message.ToolCallID] = true
		}
	}

	var calls []pendingCall
	for _, call := range messages[last].ToolCalls {
		if !answered[call.ID] {
			calls = append(calls, pendingCall{Assistant: messages[last], Call: call})
		}
	}

	return calls
}

func (c *Conversations) appendResult(ctx context.Context, turn *model.Turn, p pendingCall, content string, status model.ToolStatus, images ...model.ImageRef) (*model.Message, bool, error) {
	return c.appendResultNotes(ctx, turn, p, content, "", status, images...)
}

// appendResultNotes records a result with notes the server adds after its
// content: they survive when the content is cut.
func (c *Conversations) appendResultNotes(ctx context.Context, turn *model.Turn, p pendingCall, content, notes string, status model.ToolStatus, images ...model.ImageRef) (*model.Message, bool, error) {
	if len(content) > maxToolResultBytes {
		content = strings.ToValidUTF8(content[:maxToolResultBytes], "") + "\n[output cut: it was larger than what a tool result may hold]"
	}

	content += notes

	message := &model.Message{
		ID: resultID(turn.ID, p.Assistant.Seq, p.Call.ID), WorkspaceID: turn.WorkspaceID, TurnID: turn.ID,
		Role: model.RoleTool, Content: content, ToolCallID: p.Call.ID, ToolName: p.Call.Name, ToolStatus: status, Images: images, CreatedAt: c.now(),
	}

	err := c.Store.AppendMessage(ctx, message)
	if errors.Is(err, port.ErrConflict) {
		existing, getErr := c.Store.GetMessage(ctx, message.ID)
		if errors.Is(getErr, port.ErrNotFound) {
			// The conflict was on the order of messages, not on this
			// result: it is not recorded yet, so it is appended again.
			return message, false, errors.WithStack(c.Store.AppendMessage(ctx, message))
		}

		return existing, true, errors.WithStack(getErr)
	}

	return message, false, errors.WithStack(err)
}

// interrupt closes an open turn and answers its unresolved calls, so the
// history stays one a provider accepts.
func (c *Conversations) interrupt(ctx context.Context, turn *model.Turn) error {
	err := c.Store.MoveTurn(ctx, turn.ID, []model.TurnStatus{model.TurnRunning, model.TurnWaitingInteraction}, model.TurnInterrupted, "", c.now())
	if errors.Is(err, port.ErrConflict) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}

	turn.Status = model.TurnInterrupted
	c.steps.stop(turn.ID)

	// What the turn awaited is closed with it: an answer that comes
	// later has no turn to resume.
	if err := c.Store.CancelInteractions(ctx, turn.ID, c.now()); err != nil {
		return errors.WithStack(err)
	}

	return c.settle(ctx, turn)
}

// settle answers the calls of a turn whose loop is gone. A call that waits
// for the user is left alone.
func (c *Conversations) settle(ctx context.Context, turn *model.Turn) error {
	messages, err := c.turnMessages(ctx, turn)
	if err != nil {
		return err
	}

	for _, p := range pending(messages) {
		if p.Call.Side == model.ToolInteraction && turn.Status.Open() {
			interaction, err := c.Store.GetInteraction(ctx, turn.WorkspaceID, resultID(turn.ID, p.Assistant.Seq, p.Call.ID))
			if err == nil && interaction.Status == model.InteractionPending {
				continue
			}
		}

		content, status := "The user stopped the turn before this call returned. Nothing it may have written was saved.", model.ToolInterrupted

		// A call that had started and may have acted outside is not
		// said to have done nothing.
		if invocation, err := c.Store.GetInvocation(ctx, resultID(turn.ID, p.Assistant.Seq, p.Call.ID)); err == nil && invocation.External {
			content, status = unknownExternal, model.ToolUnknown
		}

		if _, _, err := c.appendResult(ctx, turn, p, content, status); err != nil {
			return err
		}
	}

	return nil
}

func (c *Conversations) fail(ctx context.Context, turn *model.Turn, reason string) {
	_ = c.Store.MoveTurn(context.WithoutCancel(ctx), turn.ID, []model.TurnStatus{model.TurnRunning}, model.TurnFailed, reason, c.now())
}

// StepResult is what one step added to the conversation.
type StepResult struct {
	Message *model.Message
	// Refused holds the results the server wrote itself: for calls to
	// tools the model may not use, and for requests that expect no answer.
	Refused []model.Message
	// Interactions are the requests this step shows in the conversation.
	Interactions []model.Interaction
	Turn         *model.Turn

	handed func(received bool)
}

// Step sends the conversation to the model once and records its answer. It
// goes on when the page that asked is gone, and until Stop: a page that asks
// again, back from sleep, follows the same step or gets the answer it missed.
func (c *Conversations) Step(ctx context.Context, principal *Principal, req StepRequest, onDelta func(Delta)) (*StepResult, error) {
	if _, err := c.Workspaces.Get(ctx, principal, req.WorkspaceID); err != nil {
		return nil, err
	}

	turn, err := c.Store.GetTurn(ctx, req.WorkspaceID, req.TurnID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// Another page took the turn on while this one was away.
	if req.Holder != "" && turn.Holder != req.Holder {
		return nil, errors.WithStack(errTakenOn())
	}

	return c.steps.follow(ctx, turn.ID, req.Holder, func(ctx context.Context, onDelta func(Delta)) (*StepResult, error) {
		return c.step(ctx, principal, req, onDelta)
	}, onDelta)
}

func (c *Conversations) step(ctx context.Context, principal *Principal, req StepRequest, onDelta func(Delta)) (*StepResult, error) {
	workspaceID := req.WorkspaceID

	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	turn, err := c.Store.GetTurn(ctx, workspaceID, req.TurnID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	messages, err := c.turnMessages(ctx, turn)
	if err != nil {
		return nil, err
	}

	notRunning := &TurnError{Code: TurnNotRunning, Message: turnNotRunningMessage}

	if req.After != nil {
		missed, err := c.replay(ctx, turn, messages, *req.After)
		if err != nil || missed != nil {
			return missed, err
		}

		// It failed while the page was away: the page is told why.
		if turn.Status == model.TurnFailed && turn.Error != "" {
			notRunning.Message = turn.Error
		}
	}

	if turn.Status == model.TurnWaitingInteraction {
		return nil, errors.WithStack(&TurnError{Code: WaitingInteraction, Message: "Ce tour attend votre réponse."})
	}

	if turn.Status != model.TurnRunning {
		return nil, errors.WithStack(notRunning)
	}

	if len(pending(messages)) > 0 {
		return nil, errors.WithStack(&TurnError{Code: ToolResultsMissing, Message: "Des appels d'outils attendent encore leur résultat."})
	}

	// The turn keeps its model. Whether it may still be used is checked
	// on every step, and nothing replaces a model that was withdrawn.
	resolved, err := c.resolve(ctx, principal, workspace, turn.ModelID)
	if err != nil {
		message := "Le modèle de ce tour n'est plus utilisable. Choisissez-en un autre et renvoyez votre message."

		var barred *ModelNotAllowedError
		if errors.As(err, &barred) && barred.Decision.Reason == DecisionObjects {
			message = "Le modèle de ce tour ne peut plus lire « " + strings.Join(barred.Objects, " », « ") + " ». Choisissez-en un autre et renvoyez votre message."
		}
		c.fail(ctx, turn, message)

		return nil, err
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	tools, err := c.Tools(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	view, err := c.compose(ctx, principal, workspace, manifest, turn, resolved, tools)
	if err != nil {
		var tooLarge *TurnError
		if errors.As(err, &tooLarge) {
			c.fail(ctx, turn, tooLarge.Message)
		}

		return nil, err
	}

	specs := make([]chatToolSpec, 0, len(tools))
	for _, tool := range tools {
		specs = append(specs, tool.Spec)
	}

	completion, err := Stream(ctx, resolved, view, specs, onDelta)

	// A refusal of the provider before anything came is often passing (a
	// rate limit, an overloaded server, a broken connection): it is tried
	// again, a little later each time, and the tab is told.
	for attempt := 1; attempt <= ProviderRetries && err != nil && ctx.Err() == nil && !StartedStreaming(err) && Retryable(err); attempt++ {
		delay := retryDelay(attempt)
		slog.WarnContext(ctx, "provider failure, retrying", slog.String("turn", turn.ID), slog.Int("attempt", attempt), slog.Duration("delay", delay), slog.String("error", err.Error()))
		onDelta(Delta{Retry: &Retry{Attempt: attempt, Of: ProviderRetries, DelayMS: delay.Milliseconds(), Reason: RetryReason(err)}})

		select {
		case <-time.After(delay):
			completion, err = Stream(ctx, resolved, view, specs, onDelta)
		case <-ctx.Done():
		}
	}

	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.WithStack(ctx.Err())
		}

		slog.WarnContext(ctx, "provider failure", slog.String("turn", turn.ID), slog.String("error", err.Error()))
		c.fail(ctx, turn, ProviderFailureMessage(err))

		return nil, errors.WithStack(&UpstreamFailure{Err: err})
	}

	message := &model.Message{
		WorkspaceID: workspaceID, TurnID: turn.ID, Role: model.RoleAssistant, Content: completion.Message.Content,
		PromptTokens: completion.Usage.PromptTokens, CompletionTokens: completion.Usage.CompletionTokens, CreatedAt: c.now(),
	}

	seen := map[string]bool{}
	unknown := map[string]bool{}
	// direct holds the results the server writes itself, by call.
	direct := map[string]directResult{}
	afterSeq := messages[len(messages)-1].Seq

	var interactions []*model.Interaction

	for _, call := range completion.Message.ToolCalls {
		// Results are indexed by call identifier: two calls cannot
		// share one.
		if call.ID == "" || seen[call.ID] {
			call.ID = "call_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
		}
		seen[call.ID] = true

		record := model.ToolCallRecord{ID: call.ID, Name: call.Name, Arguments: call.Arguments, Side: model.ToolLocal}

		tool, ok := findTool(tools, call.Name)

		switch {
		case !ok:
			unknown[call.ID] = true
		case tool.Side == model.ToolInteraction:
			record.Side, record.Extension = tool.Side, tool.Extension

			interaction, err := newInteraction(principal, turn, tool, record, afterSeq+1, c.now())
			if err != nil {
				direct[call.ID] = directResult{Content: "This request was not shown to the user: " + err.Error(), Status: model.ToolError}

				break
			}

			interactions = append(interactions, interaction)

			if !interaction.Blocking {
				direct[call.ID] = directResult{Content: "Shown to the user. No answer is expected.", Status: model.ToolOK}
			}
		default:
			record.Side, record.Extension = tool.Side, tool.Extension
		}

		message.ToolCalls = append(message.ToolCalls, record)
	}

	// The answer is recorded only if the turn is still running and is
	// where this step found it. A stop that landed while the model was
	// answering, or a second step sent at the same time, makes this a late
	// answer: it is dropped.
	err = c.Store.AppendAnswer(ctx, message, afterSeq, interactions)
	if errors.Is(err, port.ErrConflict) {
		return nil, errors.WithStack(notRunning)
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	result := &StepResult{Message: message, Turn: turn}

	for _, interaction := range interactions {
		result.Interactions = append(result.Interactions, *interaction)

		if interaction.Blocking {
			turn.Status = model.TurnWaitingInteraction
		}
	}

	for _, call := range message.ToolCalls {
		written, ok := direct[call.ID]
		if !ok {
			continue
		}

		recorded, _, err := c.appendResult(ctx, turn, pendingCall{Assistant: *message, Call: call}, written.Content, written.Status)
		if err != nil {
			return nil, err
		}

		result.Refused = append(result.Refused, *recorded)
	}

	for _, call := range message.ToolCalls {
		if !unknown[call.ID] {
			continue
		}

		refused, _, err := c.appendResult(ctx, turn, pendingCall{Assistant: *message, Call: call},
			fmt.Sprintf("The tool %q does not exist or is not available to you. Use only the tools you were given.", call.Name), model.ToolRefused)
		if err != nil {
			return nil, err
		}

		result.Refused = append(result.Refused, *refused)
	}

	if len(message.ToolCalls) == 0 {
		if err := c.Store.MoveTurn(ctx, turn.ID, []model.TurnStatus{model.TurnRunning}, model.TurnDone, "", c.now()); err != nil && !errors.Is(err, port.ErrConflict) {
			return nil, errors.WithStack(err)
		}

		turn.Status = model.TurnDone
	}

	return result, nil
}

// UpstreamFailure is an error of the model provider.
type UpstreamFailure struct {
	Err error
}

func (e *UpstreamFailure) Error() string { return "provider failure: " + e.Err.Error() }
func (e *UpstreamFailure) Unwrap() error { return e.Err }

// locate finds a call of a turn and tells whether it already has a result.
func (c *Conversations) locate(ctx context.Context, turn *model.Turn, callID string) (pendingCall, *model.Message, error) {
	messages, err := c.turnMessages(ctx, turn)
	if err != nil {
		return pendingCall{}, nil, err
	}

	var found *pendingCall

	for _, message := range messages {
		for _, call := range message.ToolCalls {
			if message.Role == model.RoleAssistant && call.ID == callID {
				found = &pendingCall{Assistant: message, Call: call}
			}
		}
	}

	if found == nil {
		return pendingCall{}, nil, errors.WithStack(&TurnError{Code: UnknownToolCall, Message: "Cet appel d'outil n'existe pas dans ce tour."})
	}

	existing, err := c.Store.GetMessage(ctx, resultID(turn.ID, found.Assistant.Seq, callID))
	if errors.Is(err, port.ErrNotFound) {
		return *found, nil, nil
	}

	return *found, existing, errors.WithStack(err)
}

// ToolOutcome is a recorded tool result.
type ToolOutcome struct {
	Message *model.Message
	// Replayed is true when the result existed already: nothing was
	// recorded this time.
	Replayed bool
	// Correlation is the identifier a server tool call was sent to its
	// plugin with: the audit entry and the plugin's log share it.
	Correlation string
	// Files are what a server tool produced, for the tab to offer.
	Files []ProducedFile
}

// resolveCall does what posting and invoking share: find the call, answer a
// replay, check the turn and the side, and check the policy again.
func (c *Conversations) resolveCall(ctx context.Context, principal *Principal, workspaceID, turnID, callID string, side model.ToolSide) (*model.Workspace, *model.Turn, pendingCall, *ToolOutcome, error) {
	workspace, err := c.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, nil, pendingCall{}, nil, err
	}

	turn, err := c.Store.GetTurn(ctx, workspaceID, turnID)
	if err != nil {
		return nil, nil, pendingCall{}, nil, errors.WithStack(err)
	}

	call, existing, err := c.locate(ctx, turn, callID)
	if err != nil {
		return nil, nil, pendingCall{}, nil, err
	}

	if existing != nil {
		return workspace, turn, call, &ToolOutcome{Message: existing, Replayed: true}, nil
	}

	switch {
	// A turn that waits for the user still takes the results of the
	// other calls of the same answer.
	case !turn.Status.Open():
		return nil, nil, pendingCall{}, nil, errors.WithStack(&TurnError{Code: TurnNotRunning, Message: "Ce tour n'est plus en cours. Le résultat n'a pas été enregistré."})
	case call.Call.Side != side:
		return nil, nil, pendingCall{}, nil, errors.WithStack(&TurnError{Code: WrongToolSide, Message: "Cet outil ne s'exécute pas de ce côté."})
	}

	// The tool was allowed when the model was told about it. It has to be
	// allowed still: the policy may have changed since.
	tools, err := c.Tools(ctx, principal, workspace)
	if err != nil {
		return nil, nil, pendingCall{}, nil, err
	}

	if _, allowed := findTool(tools, call.Call.Name); !allowed {
		message, replayed, err := c.appendResult(ctx, turn, call,
			fmt.Sprintf("The tool %q is no longer authorized. It was not run.", call.Call.Name), model.ToolRefused)

		return workspace, turn, call, &ToolOutcome{Message: message, Replayed: replayed}, err
	}

	return workspace, turn, call, nil, nil
}

// PostToolResult records the result of a tool the browser ran. A result is
// recorded once: posting it again returns the first one.
//
// images names pictures of the workspace the result shows, such as a
// screenshot an extension took: the tab published them before it sends the
// result, and they are kept by the digest of that version.
func (c *Conversations) PostToolResult(ctx context.Context, principal *Principal, workspaceID, turnID, callID, content string, status model.ToolStatus, images []string) (*ToolOutcome, error) {
	if status != model.ToolOK && status != model.ToolError {
		return nil, errors.Wrap(port.ErrInvalid, "tool status")
	}

	workspace, turn, call, outcome, err := c.resolveCall(ctx, principal, workspaceID, turnID, callID, model.ToolLocal)
	if err != nil || outcome != nil {
		return outcome, err
	}

	var (
		refs  []model.ImageRef
		notes string
	)

	if len(images) > 0 {
		// The result is recorded even when its pictures cannot be checked:
		// they are then left out, with a line that says so.
		manifest, err := c.Workspaces.Manifest(ctx, workspace)
		if err != nil {
			slog.WarnContext(ctx, "the images of a tool result could not be checked", slog.String("error", err.Error()))
			notes = "\n[the images of this result could not be checked and were left out]"
		} else {
			var left []string

			refs, left = resultImages(manifest, images)
			for _, note := range left {
				notes += "\n[" + note + "]"
			}
		}
	}

	message, replayed, err := c.appendResultNotes(ctx, turn, call, content, notes, status, refs...)
	if err != nil {
		return nil, err
	}

	return &ToolOutcome{Message: message, Replayed: replayed}, nil
}

// InvokeServerTool runs a server tool and records its result itself.
func (c *Conversations) InvokeServerTool(ctx context.Context, principal *Principal, workspaceID, turnID, callID string, confirmed bool) (*ToolOutcome, error) {
	workspace, turn, call, outcome, err := c.resolveCall(ctx, principal, workspaceID, turnID, callID, model.ToolServer)
	if err != nil || outcome != nil {
		return outcome, err
	}

	tools, err := c.Tools(ctx, principal, workspace)
	if err != nil {
		return nil, err
	}

	offered, found := findTool(tools, call.Call.Name)
	if offered.Remote != nil {
		return c.invokeRemote(ctx, principal, workspace, turn, call, offered, confirmed)
	}

	// A tool the policy, or the workspace, no longer offers is not run.
	tool, ok := c.serverTool(call.Call.Name)
	if !ok || !found {
		return nil, errors.WithStack(&TurnError{Code: UnknownToolCall, Message: "Cet outil n'existe plus."})
	}

	manifest, err := c.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	result, err := tool.Invoke(ctx, ToolInvocation{Principal: principal, Workspace: workspace, Manifest: manifest, Call: call.Call})
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.WithStack(ctx.Err())
		}

		result = ToolResult{Content: "The tool failed. Nothing was written.", Status: model.ToolError}
	}

	// A stop may have landed while the tool ran: a late result is dropped.
	if current, err := c.Store.GetTurn(ctx, workspaceID, turnID); err != nil || !current.Status.Open() {
		return nil, errors.WithStack(&TurnError{Code: TurnNotRunning, Message: "Ce tour n'est plus en cours. Le résultat n'a pas été enregistré."})
	}

	message, replayed, err := c.appendResult(ctx, turn, call, result.Content, result.Status)
	if err != nil {
		return nil, err
	}

	return &ToolOutcome{Message: message, Replayed: replayed}, nil
}

// Stop interrupts a turn. Stopping a turn that is over changes nothing.
func (c *Conversations) Stop(ctx context.Context, principal *Principal, workspaceID, turnID string) (*model.Turn, error) {
	if _, err := c.Workspaces.Get(ctx, principal, workspaceID); err != nil {
		return nil, err
	}

	turn, err := c.Store.GetTurn(ctx, workspaceID, turnID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if turn.Status.Open() {
		if err := c.interrupt(ctx, turn); err != nil {
			return nil, err
		}
	}

	return turn, nil
}

// SaveAgentState stores what the sandbox knows beyond the files.
func (c *Conversations) SaveAgentState(ctx context.Context, principal *Principal, workspaceID string, reads map[string]string, dir string) error {
	if _, err := c.Workspaces.Get(ctx, principal, workspaceID); err != nil {
		return err
	}

	if len(reads) > 50_000 || len(dir) > 4096 {
		return errors.Wrap(port.ErrInvalid, "agent state")
	}

	if reads == nil {
		reads = map[string]string{}
	}

	return errors.WithStack(c.Store.SaveAgentState(ctx, &model.AgentState{WorkspaceID: workspaceID, Reads: reads, Dir: dir, UpdatedAt: c.now()}))
}

// checkRewind tells whether the message at seq is one of the user that a
// new message may replace.
func (c *Conversations) checkRewind(ctx context.Context, workspaceID string, seq int) error {
	message, err := c.Store.GetMessageAt(ctx, workspaceID, seq)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return errors.WithStack(err)
	}

	if err != nil || message.Role != model.RoleUser {
		return errors.WithStack(&TurnError{Code: InvalidRewind, Message: invalidRewindMessage})
	}

	return nil
}

const turnNotRunningMessage = "Ce tour n'est plus en cours."

const invalidRewindMessage = "Ce message ne peut pas être modifié : seul un message de l'utilisateur se renvoie."

// resultImages keeps the paths that name pictures of the published revision
// a model can read, and says why it left the others out.
func resultImages(manifest model.Manifest, paths []string) ([]model.ImageRef, []string) {
	var (
		refs  []model.ImageRef
		notes []string
		seen  = map[string]bool{}
	)

	if len(paths) > 4*model.MaxResultImages {
		notes = append(notes, fmt.Sprintf("only the first %d image paths were looked at", 4*model.MaxResultImages))
		paths = paths[:4*model.MaxResultImages]
	}

	for _, raw := range paths {
		path, err := NormalizePath(raw)

		switch {
		case err != nil:
			if len(raw) > 200 {
				notes = append(notes, fmt.Sprintf("an image path of %d bytes left out: not a path of the workspace", len(raw)))
			} else {
				notes = append(notes, fmt.Sprintf("image %q left out: not a path of the workspace", raw))
			}
		case seen[path]:
			// A path named twice is shown once, without a note.
		case model.ImageMediaType(path) == "":
			notes = append(notes, fmt.Sprintf("image %s left out: only PNG, JPEG and WebP pictures are shown", path))
		default:
			// The checks of the file come before the limit, so the note
			// gives the reason that holds.
			entry, ok := manifest[path]

			switch {
			case !ok || entry.Dir:
				notes = append(notes, fmt.Sprintf("image %s left out: no such file was saved", path))
			case entry.Size > model.MaxResultImageBytes:
				notes = append(notes, fmt.Sprintf("image %s left out: larger than %d MiB", path, model.MaxResultImageBytes>>20))
			case len(refs) == model.MaxResultImages:
				notes = append(notes, fmt.Sprintf("image %s left out: a result shows %d images at most", path, model.MaxResultImages))
			default:
				refs = append(refs, model.ImageRef{Path: path, SHA256: entry.SHA256, MediaType: model.ImageMediaType(path), Size: entry.Size})
			}
		}

		seen[path] = true
	}

	return refs, notes
}
