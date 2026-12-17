package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"nekocode/internal/attachment"
	"nekocode/internal/fs"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

// maxReplayImageBytes caps image data replayed through session/load so a
// history with many large generated images cannot flood the client stream.
const maxReplayImageBytes = 8 << 20

const maxMCPServers = 16
const maxMCPConfigBytes = 64 << 10

// mcpSource namespaces MCP servers registered from ACP session setup requests.
const mcpSource = "acp"

func (s *server) newSession(ctx context.Context, params json.RawMessage) (any, *wireError) {
	_, servers, rpcErr := s.decodeSessionRequest(params, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if !s.reservePrompt(nil) {
		return nil, rpcError(-32000, "cannot create a session while a prompt is running")
	}
	previousID := s.backend.CurrentSessionID()
	if err := ctx.Err(); err != nil {
		return nil, backendError("create session", err)
	}
	defer s.cancelStaleSide()
	s.rememberSessionConfig(previousID)
	session, err := s.backend.NewSession()
	if err != nil {
		return nil, s.sessionChangeFailure(previousID, "create session", err)
	}
	if rpcErr := s.finishSessionSetup(ctx, session.ID, servers); rpcErr != nil {
		return nil, s.rollbackSession(previousID, rpcErr)
	}
	s.saveBinding(session.ID, s.binding(session.ID).settings, servers)
	return map[string]any{"sessionId": session.ID, "configOptions": s.configOptions()}, nil
}

func (s *server) loadSession(ctx context.Context, params json.RawMessage) (any, *wireError) {
	id, servers, rpcErr := s.decodeSessionRequest(params, true)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if !s.reservePrompt(nil) {
		return nil, rpcError(-32000, "cannot load a session while a prompt is running")
	}
	if !s.findWorkspaceSession(id) {
		return nil, rpcError(-32602, "unknown session %q", id)
	}
	if err := ctx.Err(); err != nil {
		return nil, backendError("load session", err)
	}
	previousID, previousMCP := s.backend.CurrentSessionID(), s.activeMCPSession
	defer s.cancelStaleSide()
	s.rememberSessionConfig(previousID)
	if err := s.backend.ResumeSession(id); err != nil {
		return nil, s.sessionChangeFailure(previousID, "load session", err)
	}
	if rpcErr := s.finishSessionSetup(ctx, id, servers); rpcErr != nil {
		return nil, s.rollbackSession(previousID, rpcErr)
	}
	if err := s.replaySession(ctx, id); err != nil {
		restoreErr := s.restoreSessionBinding(ctx, previousID, previousMCP, true)
		return nil, backendError("replay session", errors.Join(err, restoreErr))
	}
	// Do not overwrite a prior binding until the entire replay succeeds.
	s.saveBinding(id, s.binding(id).settings, servers)
	return map[string]any{"configOptions": s.configOptions()}, nil
}

func (s *server) replaySession(ctx context.Context, sessionID string) error {
	messages := s.backend.SessionMessages
	if replay, ok := s.backend.(interface {
		ReplayMessages() []controlruntime.DisplayMessage
	}); ok {
		messages = replay.ReplayMessages
	}
	for index, item := range messages() {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, update := range historyUpdates(ctx, sessionID, item, index) {
			if err := s.notifySession(ctx, sessionID, update); err != nil {
				return err
			}
		}
	}
	// The session-usage RFD asks agents to report context occupancy right
	// after a client (re)connects to an existing session, so the usage
	// indicator is populated before the next turn.
	if update := usageUpdate(s.backend.Metrics()); update != nil {
		if err := s.notifySession(ctx, sessionID, update); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// historyUpdates projects one persisted display message onto ACP session
// updates: reasoning, tool blocks, text content and images are replayed so a
// loaded session matches what the live stream would have delivered.
func historyUpdates(ctx context.Context, sessionID string, item controlruntime.DisplayMessage, messageIndex int) []map[string]any {
	var updates []map[string]any
	readImage := fs.ReadRegularFile
	imageUpdate := "agent_message_chunk"
	switch item.Role {
	case "user":
		imageUpdate = "user_message_chunk"
		readImage = func(ctx context.Context, path string, limit int64) ([]byte, error) {
			return attachment.ReadSessionFile(ctx, sessionID, path, limit)
		}
		if item.Content != "" {
			updates = append(updates, textChunk("user_message_chunk", item.Content))
		}
	case "assistant":
		if item.Reasoning != "" {
			updates = append(updates, textChunk("agent_thought_chunk", item.Reasoning))
		}
		for blockIndex, block := range item.Blocks {
			if block.Summary {
				updates = append(updates, textChunk("agent_message_chunk", block.ToolName+": "+block.Content))
				continue
			}
			if block.CallID == "" {
				updates = append(updates, textChunk("agent_message_chunk", fmt.Sprintf("Recorded tool %q is missing its call ID.", block.ToolName)))
				continue
			}
			// A fresh session/load replays a separate presentation. Its IDs cannot
			// collide with later live calls even when the provider reuses its ID.
			id := fmt.Sprintf("history:%d:%d", messageIndex, blockIndex)
			status := "completed"
			if block.IsError {
				status = "failed"
			}
			updates = append(updates, toolCall(id, block.ToolName, block.Args, status))
			if block.Content != "" {
				updates = append(updates, toolUpdateByID(id, status, block.Content))
			}
		}
		if item.Content != "" {
			updates = append(updates, textChunk("agent_message_chunk", item.Content))
		}
	default:
		return updates
	}
	for _, ref := range item.Images {
		if content := imageContent(ctx, ref, readImage); content != nil {
			updates = append(updates, map[string]any{"sessionUpdate": imageUpdate, "content": content})
		}
	}
	return updates
}

func (s *server) listSessions(params json.RawMessage) (any, *wireError) {
	var request struct {
		CWD    string  `json:"cwd"`
		Cursor *string `json:"cursor"`
	}
	if len(params) != 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, rpcError(-32602, "invalid session/list params: %v", err)
		}
	}
	if request.Cursor != nil && *request.Cursor != "" {
		return nil, rpcError(-32602, "unknown session cursor")
	}
	if request.CWD != "" && !filepath.IsAbs(request.CWD) {
		return nil, rpcError(-32602, "cwd must be absolute")
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	items := make([]map[string]any, 0)
	for _, session := range s.backend.ListSessions() {
		if filepath.Clean(session.CWD) != s.cwd || request.CWD != "" && filepath.Clean(request.CWD) != filepath.Clean(session.CWD) {
			continue
		}
		item := map[string]any{
			"sessionId": session.ID,
			"cwd":       session.CWD,
		}
		if session.UpdatedAt > 0 {
			item["updatedAt"] = time.Unix(session.UpdatedAt, 0).UTC().Format(time.RFC3339)
		}
		if session.Name != "" {
			item["title"] = session.Name
		}
		items = append(items, item)
	}
	return map[string]any{"sessions": items}, nil
}

func (s *server) deleteSession(ctx context.Context, params json.RawMessage) (any, *wireError) {
	var request struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(params, &request); err != nil || request.SessionID == "" {
		return nil, rpcError(-32602, "invalid session/delete params")
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if !s.reservePrompt(nil) {
		return nil, rpcError(-32000, "cannot delete a session while a prompt is running")
	}
	if !s.findWorkspaceSession(request.SessionID) {
		return nil, rpcError(-32602, "unknown session %q", request.SessionID)
	}
	if err := ctx.Err(); err != nil {
		return nil, backendError("delete session", err)
	}
	defer s.cancelStaleSide()
	deleteErr := s.backend.DeleteSession(request.SessionID)
	if deleteErr != nil && !sessionMutationCommitted(deleteErr) {
		return nil, backendError("delete session", deleteErr)
	}
	delete(s.bindings, request.SessionID)
	if s.activeMCPSession == request.SessionID || s.backend.CurrentSessionID() == "" {
		if err := s.backend.ReplaceMCPServers(ctx, mcpSource, nil); err != nil {
			return nil, backendError("clear session MCP servers", errors.Join(deleteErr, err))
		}
		s.activeMCPSession = ""
	}
	if deleteErr != nil {
		return nil, backendError("delete session", deleteErr)
	}
	return struct{}{}, nil
}

// findWorkspaceSession reports whether a persisted session with this ID
// belongs to the agent workspace. Unlike verifySession it does not accept the
// active-but-unpersisted session: load and delete need the on-disk record.
func (s *server) findWorkspaceSession(sessionID string) bool {
	meta, ok := s.findSession(sessionID)
	return ok && filepath.Clean(meta.CWD) == s.cwd
}

func (s *server) decodeSessionRequest(params json.RawMessage, requireID bool) (string, []controlruntime.MCPServerSpec, *wireError) {
	var request sessionRequest
	if err := json.Unmarshal(params, &request); err != nil {
		return "", nil, rpcError(-32602, "invalid session params: %v", err)
	}
	if !filepath.IsAbs(request.CWD) || filepath.Clean(request.CWD) != s.cwd {
		return "", nil, rpcError(-32602, "cwd must be the absolute agent working directory %q", s.cwd)
	}
	if requireID && request.SessionID == "" {
		return "", nil, rpcError(-32602, "sessionId is required")
	}
	if len(request.AdditionalDirectories) != 0 {
		return "", nil, rpcError(-32602, "additionalDirectories are not supported")
	}
	servers, rpcErr := sessionMCPServers(request.MCPServers)
	if rpcErr != nil {
		return "", nil, rpcErr
	}
	if len(servers) > 0 && !s.allowClientMCP {
		return "", nil, rpcError(-32602, "client-supplied MCP servers are disabled; start with --allow-client-mcp only for trusted clients")
	}
	return request.SessionID, servers, nil
}

// ACP v1 declares only stdio here. Validate and convert the complete batch
// before switching sessions, preserving the wire order and size limits.
func sessionMCPServers(servers []mcpServerRef) ([]controlruntime.MCPServerSpec, *wireError) {
	if len(servers) > maxMCPServers {
		return nil, rpcError(-32602, "at most %d MCP servers are allowed", maxMCPServers)
	}
	specs := make([]controlruntime.MCPServerSpec, 0, len(servers))
	seen := make(map[string]bool, len(servers))
	total := 0
	for i, server := range servers {
		switch server.Type {
		case "", "stdio":
		case "http", "sse":
			return nil, rpcError(-32602, "mcpServers[%d]: %s MCP servers are not supported", i, server.Type)
		default:
			return nil, rpcError(-32602, "mcpServers[%d]: unknown MCP server type %q", i, server.Type)
		}
		if !protocol.ValidMCPServerName(server.Name) || strings.TrimSpace(server.Command) == "" {
			return nil, rpcError(-32602, "mcpServers[%d]: stdio server requires name and command", i)
		}
		if seen[server.Name] {
			return nil, rpcError(-32602, "mcpServers[%d]: duplicate server name %q", i, server.Name)
		}
		seen[server.Name] = true
		cfg := controlruntime.MCPServerConfig{Command: server.Command, Args: server.Args, Env: make(map[string]string, len(server.Env)), Enabled: true}
		total += len(server.Name) + len(server.Command)
		for _, arg := range server.Args {
			total += len(arg)
		}
		for _, v := range server.Env {
			if _, exists := cfg.Env[v.Name]; exists {
				return nil, rpcError(-32602, "mcpServers[%d]: duplicate environment variable %q", i, v.Name)
			}
			cfg.Env[v.Name] = v.Value
			total += len(v.Name) + len(v.Value)
		}
		if err := cfg.ValidateLaunch(); err != nil {
			return nil, rpcError(-32602, "mcpServers[%d]: %v", i, err)
		}
		if total > maxMCPConfigBytes {
			return nil, rpcError(-32602, "MCP server configuration exceeds %d bytes", maxMCPConfigBytes)
		}
		specs = append(specs, controlruntime.MCPServerSpec{Name: server.Name, Config: cfg})
	}
	return specs, nil
}

func (s *server) finishSessionSetup(ctx context.Context, id string, servers []controlruntime.MCPServerSpec) *wireError {
	if err := s.applySessionConfig(id); err != nil {
		return backendError("apply session config", err)
	}
	if err := s.replaceSessionMCP(ctx, id, servers); err != nil {
		return backendError("replace MCP servers", err)
	}
	return nil
}

// A failed load can replace the servers even when reloading the same session.
func (s *server) restoreSessionBinding(ctx context.Context, previous, owner string, serversReplaced bool) error {
	var err error
	if serversReplaced || s.backend.CurrentSessionID() != previous {
		err = s.restoreSession(previous)
		if s.backend.CurrentSessionID() != previous {
			owner = ""
		}
	}
	if !serversReplaced && s.activeMCPSession == owner {
		return err
	}
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if mcpErr := s.replaceSessionMCP(restoreCtx, owner, s.bindings[owner].servers); mcpErr != nil {
		s.activeMCPSession = "" // Retry the binding on the next prompt.
		return errors.Join(err, fmt.Errorf("restore session MCP servers: %w", mcpErr))
	}
	return err
}

func (s *server) activateSessionMCP(ctx context.Context, sessionID string) error {
	if s.activeMCPSession == sessionID {
		return nil
	}
	return s.replaceSessionMCP(ctx, sessionID, s.bindings[sessionID].servers)
}

func (s *server) replaceSessionMCP(ctx context.Context, sessionID string, servers []controlruntime.MCPServerSpec) error {
	if err := s.backend.ReplaceMCPServers(ctx, mcpSource, cloneMCPServerSpecs(servers)); err != nil {
		return err
	}
	s.activeMCPSession = sessionID
	return nil
}

func sessionMutationCommitted(err error) bool {
	var committed interface{ MutationCommitted() bool }
	return errors.As(err, &committed) && committed.MutationCommitted()
}

func (s *server) sessionChangeFailure(previousID, action string, err error) *wireError {
	failure := backendError(action, err)
	if sessionMutationCommitted(err) {
		return s.rollbackSession(previousID, failure)
	}
	return failure
}

func (s *server) rollbackSession(previousID string, failure *wireError) *wireError {
	if err := s.restoreSession(previousID); err != nil {
		return rpcError(failure.Code, "%s; %v", failure.Message, err)
	}
	return failure
}

func (s *server) restoreSession(previousID string) error {
	if previousID == "" {
		if current := s.backend.CurrentSessionID(); current != "" {
			s.configPending = true
			return fmt.Errorf("active session is %q", current)
		}
		return nil
	}
	var restoreErr error
	if s.backend.CurrentSessionID() != previousID {
		if err := s.backend.ResumeSession(previousID); err != nil {
			restoreErr = fmt.Errorf("restore previous session %q: %w", previousID, err)
			if s.backend.CurrentSessionID() != previousID {
				s.configPending = true
				return restoreErr
			}
		}
	}
	if err := s.applySessionConfig(previousID); err != nil {
		return errors.Join(restoreErr, fmt.Errorf("restore settings for previous session %q: %w", previousID, err))
	}
	return restoreErr
}

func cloneMCPServerSpecs(servers []controlruntime.MCPServerSpec) []controlruntime.MCPServerSpec {
	cloned := make([]controlruntime.MCPServerSpec, len(servers))
	for i, server := range servers {
		cloned[i] = controlruntime.MCPServerSpec{Name: server.Name, Config: server.Config.Clone()}
	}
	return cloned
}

func (s *server) findSession(id string) (controlruntime.SessionMeta, bool) {
	for _, item := range s.backend.ListSessions() {
		if item.ID == id {
			return item, true
		}
	}
	return controlruntime.SessionMeta{}, false
}

// imageContent converts a persisted image reference into an ACP image content
// block. Images that cannot be read (or exceed the replay cap) are skipped.
func imageContent(ctx context.Context, ref controlruntime.ImageRef, readImage func(context.Context, string, int64) ([]byte, error)) map[string]any {
	mime := imageMIME(ref.Path)
	if mime == "" {
		return nil
	}
	data, err := readImage(ctx, ref.Path, maxReplayImageBytes)
	if err != nil || len(data) == 0 {
		return nil
	}
	content := map[string]any{
		"type":     "image",
		"data":     base64.StdEncoding.EncodeToString(data),
		"mimeType": mime,
	}
	if ref.URL != "" {
		content["uri"] = ref.URL
	}
	return content
}

func imageMIME(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}
