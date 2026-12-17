package a2a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/secrets"
	"nekocode/protocol"
)

// Store only routing information. One immutable file per task avoids rewriting
// other agents' records and survives runtime rebuilds and session resumption.
type binding struct {
	Owner             protocol.RoleIdentity `json:"owner,omitzero"`
	Agent             string                `json:"agent"`
	CardURLHash       string                `json:"card_url_hash,omitempty"`
	CardURL           string                `json:"card_url,omitempty"` // Older records used the complete discovery URL.
	CredentialBinding string                `json:"credential_binding"`
	Endpoint          a2a.AgentInterface    `json:"endpoint"`
	TaskID            a2a.TaskID            `json:"task_id"`
	ContextID         string                `json:"context_id"`
}

func cardURLHash(raw string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) }

func (b binding) checkConfig(cfg agentConfig) error {
	cardMatches := cfg.CardURL == b.CardURL
	if b.CardURLHash != "" {
		cardMatches = cardURLHash(cfg.CardURL) == b.CardURLHash
	}
	if !cardMatches {
		return fmt.Errorf("configured Agent Card changed since dispatch")
	}
	if b.CredentialBinding != cfg.credentialBinding() {
		return fmt.Errorf("configured Agent credential settings changed since dispatch")
	}
	return nil
}

func (b binding) matches(task *a2a.Task) bool {
	return task != nil && task.ID == b.TaskID && task.ContextID == b.ContextID && validTaskState(task.Status.State)
}

func validTaskState(s a2a.TaskState) bool {
	return s.Terminal() || s == a2a.TaskStateSubmitted || s == a2a.TaskStateWorking || s == a2a.TaskStateInputRequired || s == a2a.TaskStateAuthRequired
}

const maxBindingBytes = 1 << 20

func readBinding(ctx context.Context, root *os.Root, filename string) (binding, error) {
	var record binding
	data, err := fs.ReadRegularFileAt(ctx, root, filename, maxBindingBytes)
	if err != nil {
		return record, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return record, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return record, errors.New("invalid saved A2A binding: expected one object")
	}
	if !protocol.TaskRoleFromContext(ctx).Allows(record.Owner) {
		return binding{}, os.ErrNotExist
	}
	if strings.HasSuffix(filename, ".context") {
		if record.TaskID != "" {
			return record, errors.New("invalid saved A2A context binding")
		}
	} else if !validIdentifier(record.Endpoint.ProtocolBinding, string(record.TaskID)) {
		return record, errors.New("invalid saved A2A task ID")
	}
	if record.CardURLHash != "" {
		digest, err := hex.DecodeString(record.CardURLHash)
		if err != nil || len(digest) != sha256.Size || record.CardURL != "" {
			return record, errors.New("invalid saved A2A discovery binding")
		}
	} else if record.CardURL == "" {
		return record, errors.New("missing saved A2A discovery binding")
	}
	if record.CredentialBinding == "" || !aliasPattern.MatchString(record.Agent) || record.ContextID == "" || record.Endpoint.URL == "" || !supportedInterface(&record.Endpoint) {
		return record, errors.New("invalid saved A2A task binding")
	}
	return record, nil
}

// Historical task refs also identify their conversation. Direct messages use
// a separate file suffix so task listing and polling stay task-only.
func readContext(ctx context.Context, root *os.Root, ref, alias string) (binding, error) {
	id, err := uuid.Parse(ref)
	if err != nil || id.String() != ref {
		return binding{}, fmt.Errorf("invalid local context_ref")
	}
	b, err := readBinding(ctx, root, ref+".json")
	if errors.Is(err, os.ErrNotExist) {
		b, err = readBinding(ctx, root, ref+".context")
	}
	if errors.Is(err, os.ErrNotExist) {
		return binding{}, fmt.Errorf("unknown context_ref in current session")
	}
	if err == nil && b.Agent != alias {
		return binding{}, fmt.Errorf("context_ref belongs to a different agent")
	}
	return b, err
}

type result struct {
	ContextRef string       `json:"context_ref,omitempty"`
	Ref        string       `json:"ref,omitempty"`
	Task       *a2a.Task    `json:"task,omitempty"`
	Message    *a2a.Message `json:"message,omitempty"`
	Saved      bool         `json:"saved_result,omitempty"`
	Warning    string       `json:"warning,omitempty"`
}

var errNoSession = errors.New("no active session")

// Pin each directory by handle so a resumed session cannot follow a linked
// task directory into another session. Only dispatch creates directories.
func (m *Manager) taskRoot(create bool) (*os.Root, error) {
	if m.session == nil {
		return nil, errNoSession
	}
	owner := m.session()
	if owner == "" {
		return nil, errNoSession
	}
	if !filepath.IsLocal(owner) || filepath.Base(owner) != owner || owner == "." || strings.ContainsAny(owner, `/\`) {
		return nil, fmt.Errorf("no valid active session")
	}
	root, err := os.OpenRoot(m.home)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"sessions", owner, "a2a"} {
		child, err := openTaskDirectory(root, name, create)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		root = child
	}
	return root, nil
}

func openTaskDirectory(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("invalid A2A task directory %q", name)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	actual, err := child.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		_ = child.Close()
		return nil, fmt.Errorf("A2A task directory %q changed while opening", name)
	}
	return child, nil
}

func saveTaskFile(root *os.Root, filename string, data []byte) error {
	tmp := uuid.NewString() + ".tmp"
	f, err := root.OpenFile(tmp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func(path string) { _ = root.Remove(path) }(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, filename)
}

// Bound terminal snapshots, including peers that disregard the requested history length.
const maxTerminalBytes = 8 << 20

// A peer may put a response only in history. Keep the newest entry only when
// it is an agent message for this task and distinct from the status message.
func lastAgentMessage(task *a2a.Task) *a2a.Message {
	if len(task.History) == 0 {
		return nil
	}
	last := task.History[len(task.History)-1]
	if last == nil || last.Role != a2a.MessageRoleAgent || last.ID == "" || len(last.Parts) == 0 ||
		(last.TaskID != "" && last.TaskID != task.ID) || (last.ContextID != "" && last.ContextID != task.ContextID) ||
		(task.Status.Message != nil && task.Status.Message.ID == last.ID) {
		return nil
	}
	return last
}

func (out result) rememberTerminal(root *os.Root) result {
	if out.Task == nil || !out.Task.Status.State.Terminal() {
		return out
	}
	task := *out.Task
	task.History, task.Metadata = nil, nil
	if last := lastAgentMessage(out.Task); last != nil {
		task.History = []*a2a.Message{last}
	}
	data, err := json.Marshal(task)
	if err == nil && len(data) <= maxTerminalBytes {
		data = []byte(secrets.Redact(string(data)))
		var saved a2a.Task
		if len(data) <= maxTerminalBytes && json.Unmarshal(data, &saved) == nil && saved.ID == task.ID && saved.ContextID == task.ContextID && saved.Status.State == task.Status.State {
			if err := saveTaskFile(root, out.Ref+".result", data); err == nil {
				return out
			}
		}
	}
	out.Warning = "已收到远端终态，但未能保存本地结果。请保留本次返回内容。"
	return out
}

func readTerminal(ctx context.Context, root *os.Root, ref string, b binding) (*a2a.Task, error) {
	data, err := fs.ReadRegularFileAt(ctx, root, ref+".result", maxTerminalBytes)
	if err != nil {
		return nil, err
	}
	var task a2a.Task
	if err := json.Unmarshal(data, &task); err != nil {
		return nil, err
	}
	if !b.matches(&task) || !task.Status.State.Terminal() {
		return nil, errors.New("invalid saved terminal task")
	}
	return &task, nil
}

const maxPayloadBytes = 1 << 20

type sendInput struct {
	text       string
	contextRef string
	data       *a2a.Data
	file       *a2a.Part
}

// WithSendScope shares dispatch decisions across the model's tool calls in one
// foreground run. A new run starts with an independent set of peers.
func WithSendScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, sendScopeKey{}, new(sync.Map))
}

type sendScopeKey struct{}

type peerDispatch struct {
	busy    chan struct{}
	blocked bool
}

var errDifferentContext = errors.New("the peer returned a different context; the request may already have been executed; do not resend")
var errSendPreflight = errors.New("A2A request was not sent")

// Only a local preflight/dial failure or an explicit protocol rejection
// establishes that a new send is safe. A lost or malformed receipt does not.
func rejectedBeforeExecution(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	for _, rejection := range []error{
		errSendPreflight, a2a.ErrParseError, a2a.ErrInvalidRequest, a2a.ErrInvalidParams,
		a2a.ErrMethodNotFound, a2a.ErrTaskNotFound, a2a.ErrUnsupportedOperation,
		a2a.ErrUnsupportedContentType, a2a.ErrExtensionSupportRequired, a2a.ErrVersionNotSupported,
		a2a.ErrUnauthenticated, a2a.ErrUnauthorized,
	} {
		if errors.Is(err, rejection) {
			return true
		}
	}
	return false
}

// Direct messages have a conversation but no pollable task.
func (b binding) save(root *os.Root) (string, error) {
	suffix := ".context"
	if b.TaskID != "" {
		suffix = ".json"
	}
	record, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	if len(record) > maxBindingBytes {
		return "", fmt.Errorf("task binding exceeds %d bytes", maxBindingBytes)
	}
	ref := uuid.NewString()
	return ref, saveTaskFile(root, ref+suffix, record)
}

func (input sendInput) parts(alias string) (a2a.ContentParts, error) {
	text, data := input.text, input.data
	if alias == "" || (strings.TrimSpace(text) == "" && data == nil && input.file == nil) {
		return nil, fmt.Errorf("send requires an agent and text, data or file")
	}
	if len(text) > maxPayloadBytes {
		return nil, fmt.Errorf("task text exceeds 1 MiB")
	}
	var parts a2a.ContentParts
	if strings.TrimSpace(text) != "" {
		parts = append(parts, a2a.NewTextPart(text))
	}
	payloadSize := len(text)
	if data != nil {
		encoded, err := json.Marshal(data.Value)
		if err != nil {
			return nil, fmt.Errorf("invalid task data: %w", err)
		}
		if len(encoded) > maxPayloadBytes-len(text) {
			return nil, fmt.Errorf("task text and data exceed 1 MiB")
		}
		payloadSize += len(encoded)
		part := a2a.NewDataPart(data.Value)
		part.MediaType = "application/json"
		parts = append(parts, part)
	}
	if file := input.file; file != nil {
		size := len(file.Raw()) + len(file.URL()) + len(file.Filename) + len(file.MediaType)
		if size > maxPayloadBytes-payloadSize {
			return nil, fmt.Errorf("task text, data and file exceed 1 MiB")
		}
		parts = append(parts, file)
	}
	return parts, nil
}

func (c *connection) checkInput(alias string, input sendInput) error {
	if file := input.file; file != nil && c.soleInputMode != "" && file.MediaType != "" {
		mode, _, _ := mime.ParseMediaType(file.MediaType)
		if mode != c.soleInputMode {
			return fmt.Errorf("%s advertises only %s input; incompatible file.media_type. No task was sent", alias, c.soleInputMode)
		}
	}
	switch c.soleInputMode {
	case "text/plain":
		if input.data != nil {
			return fmt.Errorf("%s advertises only text/plain input; use text without data. No task was sent", alias)
		}
	case "application/json":
		if strings.TrimSpace(input.text) != "" {
			return fmt.Errorf("%s advertises only application/json input; use data without text. No task was sent", alias)
		}
	}
	return nil
}

func (m *Manager) dispatch(ctx context.Context, alias string, input sendInput) (result, error) {
	if err := ctx.Err(); err != nil {
		return result{}, err
	}
	var peer *peerDispatch
	if peers, ok := ctx.Value(sendScopeKey{}).(*sync.Map); ok {
		entry, _ := peers.LoadOrStore(alias, &peerDispatch{busy: make(chan struct{}, 1)})
		peer = entry.(*peerDispatch)
		select {
		case <-ctx.Done():
			return result{}, ctx.Err()
		case peer.busy <- struct{}{}:
			defer func() { <-peer.busy }()
		}
		if peer.blocked {
			return result{}, fmt.Errorf("no new message was sent to %s: an earlier dispatch may already have been executed. Check with the user before sending again in a new turn", alias)
		}
	}
	parts, err := input.parts(alias)
	if err != nil {
		return result{}, err
	}
	root, err := m.taskRoot(true)
	if err != nil {
		return result{}, err
	}
	defer cleanup.Close(root)
	var previous *binding
	if input.contextRef != "" {
		b, err := readContext(ctx, root, input.contextRef, alias)
		if err != nil {
			return result{}, err
		}
		previous = &b
	}
	c, err := m.connect(ctx, alias, previous)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = c.client.Destroy() }()
	if err := c.checkInput(alias, input); err != nil {
		return result{}, err
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, parts...)
	if previous != nil {
		msg.ContextID = previous.ContextID
		if previous.TaskID != "" {
			msg.ReferenceTasks = []a2a.TaskID{previous.TaskID}
		}
	}
	response, err := c.send(ctx, msg)
	if err != nil {
		if peer != nil && !rejectedBeforeExecution(err) {
			peer.blocked = true
		}
		if errors.Is(err, errDifferentContext) {
			return result{}, fmt.Errorf("%w (sent message ID %s). Explain the mismatch and ask the user whether to start a new conversation", err, receiptID(string(msg.ID)))
		}
		return result{}, err
	}
	b := binding{
		Owner: protocol.TaskRoleFromContext(ctx).Role, Agent: alias,
		CardURLHash: cardURLHash(c.cardURL), Endpoint: c.endpoint, CredentialBinding: c.credentialBinding,
	}
	switch {
	case response.Task != nil:
		b.ContextID, b.TaskID = response.Task.ContextID, response.Task.ID
	case previous != nil || response.Message.ContextID == "":
		response.ContextRef = input.contextRef
		return response, nil
	default:
		b.ContextID = response.Message.ContextID
	}
	ref, err := b.save(root)
	if err != nil {
		if response.Task == nil {
			response.Warning = "已收到远端消息，但未能保存本地对话引用。"
			return response, nil
		}
		if peer != nil {
			peer.blocked = true
		}
		return result{}, fmt.Errorf("remote task accepted by %s (task ID %s, context ID %s, message ID %s) but could not save reference: %w; do not resend",
			alias, receiptID(string(b.TaskID)), receiptID(b.ContextID), msg.ID, err)
	}
	response.ContextRef = ref
	if response.Task == nil {
		return response, nil
	}
	response.Ref = ref
	return response.rememberTerminal(root), nil
}

func (m *Manager) task(ctx context.Context, action, ref string) (result, error) {
	if action != "status" && action != "cancel" && action != "reply" {
		return result{}, fmt.Errorf("unknown A2A task action %q", action)
	}
	id, err := uuid.Parse(ref)
	if err != nil || id.String() != ref {
		return result{}, fmt.Errorf("invalid local task ref")
	}
	root, err := m.taskRoot(false)
	if errors.Is(err, os.ErrNotExist) {
		return result{}, fmt.Errorf("unknown task ref in current session")
	}
	if err != nil {
		return result{}, err
	}
	defer cleanup.Close(root)
	b, err := readBinding(ctx, root, ref+".json")
	if errors.Is(err, os.ErrNotExist) {
		return result{}, fmt.Errorf("unknown task ref in current session")
	}
	if err != nil {
		return result{}, err
	}
	cfg, err := m.enabledAgent(b.Agent)
	if err != nil {
		return result{}, err
	}
	if err := b.checkConfig(cfg); err != nil {
		return result{}, err
	}
	if task, err := readTerminal(ctx, root, ref, b); err == nil {
		return result{Ref: ref, Task: task, Saved: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return result{}, err
	}
	if action == "reply" {
		// Multiple clients can resume one session. Claim this interaction before
		// showing its prompt and release it after the final send or cancellation.
		lock, err := filelock.OpenInRoot(root, ref+".reply.lock")
		if err != nil {
			return result{}, err
		}
		defer cleanup.Close(lock)
		acquired, err := filelock.TryLock(lock)
		if err != nil {
			return result{}, err
		}
		if !acquired {
			return result{}, fmt.Errorf("another client is already answering this task")
		}
	}
	task, err := m.fetchTask(ctx, b, action == "cancel")
	if err != nil {
		return result{}, err
	}
	out := result{Task: task}
	if action == "reply" && !task.Status.State.Terminal() {
		out, err = m.reply(ctx, b, task)
		if err != nil {
			return result{}, err
		}
	}
	out.Ref = ref
	return out.rememberTerminal(root), nil
}

// Release the initial connection before waiting for a human reply.
func (m *Manager) fetchTask(ctx context.Context, b binding, cancel bool) (*a2a.Task, error) {
	c, err := m.connect(ctx, b.Agent, &b)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.client.Destroy() }()
	task, err := c.getBoundTask(ctx, b)
	if err != nil {
		return nil, err
	}
	if cancel && !task.Status.State.Terminal() {
		task, err = c.client.CancelTask(c.authenticated(ctx), &a2a.CancelTaskRequest{ID: b.TaskID})
		if errors.Is(err, a2a.ErrTaskNotCancelable) {
			task, err = c.terminalAfterRejection(ctx, b, err)
		}
		if err != nil {
			return nil, err
		}
		if !b.matches(task) {
			return nil, fmt.Errorf("remote cancel returned a different task")
		}
	}
	return task, nil
}

func (m *Manager) reply(ctx context.Context, b binding, task *a2a.Task) (result, error) {
	if task.Status.State != a2a.TaskStateInputRequired && task.Status.State != a2a.TaskStateAuthRequired {
		return result{}, fmt.Errorf("task is %s; reply requires INPUT_REQUIRED or AUTH_REQUIRED", task.Status.State)
	}
	msg, err := m.answer(ctx, b.Agent, task)
	if err != nil {
		return result{}, err
	}
	// Another client can answer or replace the question while the host is
	// waiting for the user. Refresh the configured connection and the prompt.
	current, err := m.connect(ctx, b.Agent, &b)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = current.client.Destroy() }()
	latest, err := current.getBoundTask(ctx, b)
	if err != nil {
		return result{}, err
	}
	// An agent can resume as soon as it receives out-of-band authorization.
	if latest.Status.State.Terminal() || (task.Status.State == a2a.TaskStateAuthRequired && latest.Status.State != task.Status.State) {
		return result{Task: latest}, nil
	}
	// Without an in-band prompt the status timestamp, when supplied, also
	// distinguishes consecutive out-of-band authorization requests.
	prompt := pendingPrompt(task)
	changedAuthorization := task.Status.State == a2a.TaskStateAuthRequired && prompt == nil && !reflect.DeepEqual(task.Status.Timestamp, latest.Status.Timestamp)
	if latest.Status.State != task.Status.State || changedAuthorization || !reflect.DeepEqual(prompt, pendingPrompt(latest)) {
		return result{}, fmt.Errorf("remote prompt changed; no answer sent, check task status")
	}
	out, err := current.send(ctx, msg)
	if errors.Is(err, a2a.ErrUnsupportedOperation) {
		out.Task, err = current.terminalAfterRejection(ctx, b, err)
	}
	if err != nil {
		return result{}, err
	}
	if out.Task != nil && !b.matches(out.Task) {
		return result{}, fmt.Errorf("remote reply returned a different task")
	}
	return out, nil
}

// The task can finish between the preflight check and a cancel or reply.
// Reconcile a rejected operation once and never resend the user's decision.
func (c *connection) terminalAfterRejection(ctx context.Context, b binding, rejected error) (*a2a.Task, error) {
	task, err := c.getBoundTask(ctx, b)
	if err == nil && task.Status.State.Terminal() {
		return task, nil
	}
	return nil, rejected
}

func (c *connection) getBoundTask(ctx context.Context, b binding) (*a2a.Task, error) {
	task, err := c.client.GetTask(c.authenticated(ctx), &a2a.GetTaskRequest{ID: b.TaskID, HistoryLength: new(1)})
	if errors.Is(err, a2a.ErrTaskNotFound) {
		return nil, fmt.Errorf("%s previously accepted task %s but can no longer find it: %w; outcome unknown, do not automatically resend", b.Agent, receiptID(string(b.TaskID)), err)
	}
	if err != nil {
		return nil, err
	}
	if !b.matches(task) {
		return nil, fmt.Errorf("remote task identity mismatch")
	}
	return task, nil
}

// Remote identifiers are opaque. Keep ordinary IDs exact (including escaped
// control characters), and label oversized IDs rather than printing partial IDs.
func receiptID(id string) string {
	if len(id) > 128 {
		return fmt.Sprintf("[omitted, %d bytes]", len(id))
	}
	return fmt.Sprintf("%q", secrets.Redact(id))
}

func (c *connection) send(ctx context.Context, msg *a2a.Message) (result, error) {
	if err := ctx.Err(); err != nil {
		return result{}, fmt.Errorf("%w: %w", errSendPreflight, err)
	}
	req := &a2a.SendMessageRequest{Message: msg, Config: &a2a.SendMessageConfig{ReturnImmediately: !c.waitForCompletion, HistoryLength: new(1)}}
	response, err := c.client.SendMessage(c.authenticated(ctx), req)
	if err != nil {
		return result{}, fmt.Errorf("A2A send (%s): %w; if delivery is uncertain do not automatically resend", msg.ID, err)
	}
	switch v := response.(type) {
	case *a2a.Task:
		if v == nil || !validIdentifier(c.endpoint.ProtocolBinding, string(v.ID)) || v.ContextID == "" || !validTaskState(v.Status.State) {
			return result{}, fmt.Errorf("remote returned a task without a usable identity or state (sent message ID %s); do not resend", msg.ID)
		}
		if msg.ContextID != "" && v.ContextID != msg.ContextID {
			return result{}, errDifferentContext
		}
		return result{Task: v}, nil
	case *a2a.Message:
		if v == nil || v.ID == "" || v.Role != a2a.MessageRoleAgent || len(v.Parts) == 0 || slices.ContainsFunc(v.Parts, func(p *a2a.Part) bool { return p == nil || p.Content == nil }) {
			return result{}, fmt.Errorf("remote returned an invalid agent message (sent message ID %s); do not resend", msg.ID)
		}
		if msg.ContextID != "" && v.ContextID != "" && v.ContextID != msg.ContextID {
			return result{}, errDifferentContext
		}
		if msg.TaskID != "" && v.TaskID != "" && v.TaskID != msg.TaskID {
			return result{}, fmt.Errorf("remote message belongs to a different task (sent message ID %s); do not resend", msg.ID)
		}
		return result{Message: v}, nil
	default:
		return result{}, fmt.Errorf("unexpected A2A response (sent message ID %s); do not resend", msg.ID)
	}
}
