package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
	"nekocode/util/fs"
)

// maxReplayImageBytes caps image data replayed through session/load so a
// history with many large generated images cannot flood the client stream.
const maxReplayImageBytes = 8 << 20

const maxMCPServers = 16
const maxMCPConfigBytes = 64 << 10

// mcpSource namespaces MCP servers registered from ACP session setup requests.
const mcpSource = "acp"

func (s *server) newSession(ctx context.Context, params json.RawMessage) (any, *wireError) {
	request, rpcErr := s.decodeSessionRequest(params, false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.hasActiveTurn() {
		return nil, rpcError(-32000, "cannot create a session while a prompt is running")
	}
	previousID := s.backend.CurrentSessionID()
	if err := ctx.Err(); err != nil {
		return nil, backendError("create session", err)
	}
	session, err := s.backend.NewSession()
	if err != nil {
		return nil, s.sessionChangeFailure(previousID, "create session", err)
	}
	if rpcErr := s.finishSessionSetup(ctx, session.ID, request); rpcErr != nil {
		return nil, s.rollbackSession(previousID, rpcErr)
	}
	return map[string]any{"sessionId": session.ID, "configOptions": s.configOptions()}, nil
}

func (s *server) loadSession(ctx context.Context, params json.RawMessage) (any, *wireError) {
	request, rpcErr := s.decodeSessionRequest(params, true)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.hasActiveTurn() {
		return nil, rpcError(-32000, "cannot load a session while a prompt is running")
	}
	if !s.findWorkspaceSession(request.SessionID) {
		return nil, rpcError(-32602, "unknown session %q", request.SessionID)
	}
	if err := ctx.Err(); err != nil {
		return nil, backendError("load session", err)
	}
	previousID, previousMCP := s.backend.CurrentSessionID(), s.activeMCPSession
	priorSpecs, hadSpecs := s.sessionMCPConfigs[request.SessionID]
	if err := s.backend.ResumeSession(request.SessionID); err != nil {
		return nil, s.sessionChangeFailure(previousID, "load session", err)
	}
	if rpcErr := s.finishSessionSetup(ctx, request.SessionID, request); rpcErr != nil {
		return nil, s.rollbackSession(previousID, rpcErr)
	}
	if err := s.replaySession(ctx, request.SessionID); err != nil {
		if hadSpecs {
			s.sessionMCPConfigs[request.SessionID] = priorSpecs
		} else {
			delete(s.sessionMCPConfigs, request.SessionID)
		}
		restoreErr := s.restoreSessionBinding(ctx, previousID, previousMCP, true)
		return nil, backendError("replay session", errors.Join(err, restoreErr))
	}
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
	if s.hasActiveTurn() {
		return nil, rpcError(-32000, "cannot delete a session while a prompt is running")
	}
	if !s.findWorkspaceSession(request.SessionID) {
		return nil, rpcError(-32602, "unknown session %q", request.SessionID)
	}
	if err := ctx.Err(); err != nil {
		return nil, backendError("delete session", err)
	}
	deleteErr := s.backend.DeleteSession(request.SessionID)
	if deleteErr != nil && !sessionMutationCommitted(deleteErr) {
		return nil, backendError("delete session", deleteErr)
	}
	delete(s.sessionConfigs, request.SessionID)
	delete(s.sessionMCPConfigs, request.SessionID)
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

func (s *server) decodeSessionRequest(params json.RawMessage, requireID bool) (sessionRequest, *wireError) {
	var request sessionRequest
	if err := json.Unmarshal(params, &request); err != nil {
		return request, rpcError(-32602, "invalid session params: %v", err)
	}
	if !filepath.IsAbs(request.CWD) || filepath.Clean(request.CWD) != s.cwd {
		return request, rpcError(-32602, "cwd must be the absolute agent working directory %q", s.cwd)
	}
	if requireID && request.SessionID == "" {
		return request, rpcError(-32602, "sessionId is required")
	}
	if rpcErr := validateMCPServers(request.MCPServers); rpcErr != nil {
		return request, rpcErr
	}
	if len(request.MCPServers) > 0 && !s.allowClientMCP {
		return request, rpcError(-32602, "client-supplied MCP servers are disabled; start with --allow-client-mcp only for trusted clients")
	}
	if len(request.AdditionalDirectories) != 0 {
		return request, rpcError(-32602, "additionalDirectories are not supported")
	}
	return request, nil
}

// validateMCPServers checks the client-supplied server list. stdio is the ACP
// v1 baseline transport and must be accepted; http and sse stay behind the
// mcpCapabilities declaration, which this agent leaves off.
func validateMCPServers(servers []mcpServerRef) *wireError {
	if len(servers) > maxMCPServers {
		return rpcError(-32602, "at most %d MCP servers are allowed", maxMCPServers)
	}
	seen := make(map[string]struct{}, len(servers))
	totalBytes := 0
	for index, server := range servers {
		switch server.Type {
		case "", "stdio":
			if strings.TrimSpace(server.Name) == "" || strings.TrimSpace(server.Command) == "" {
				return rpcError(-32602, "mcpServers[%d]: stdio server requires name and command", index)
			}
		case "http", "sse":
			return rpcError(-32602, "mcpServers[%d]: %s MCP servers are not supported", index, server.Type)
		default:
			return rpcError(-32602, "mcpServers[%d]: unknown MCP server type %q", index, server.Type)
		}
		if _, exists := seen[server.Name]; exists {
			return rpcError(-32602, "mcpServers[%d]: duplicate server name %q", index, server.Name)
		}
		seen[server.Name] = struct{}{}
		if strings.ContainsRune(server.Command, 0) {
			return rpcError(-32602, "mcpServers[%d]: invalid command", index)
		}
		totalBytes += len(server.Name) + len(server.Command)
		for _, arg := range server.Args {
			if strings.ContainsRune(arg, 0) {
				return rpcError(-32602, "mcpServers[%d]: invalid command argument", index)
			}
			totalBytes += len(arg)
		}
		envNames := make(map[string]bool, len(server.Env))
		for _, variable := range server.Env {
			if variable.Name == "" || strings.ContainsAny(variable.Name, "=\x00") {
				return rpcError(-32602, "mcpServers[%d]: invalid environment variable name", index)
			}
			if strings.ContainsRune(variable.Value, 0) {
				return rpcError(-32602, "mcpServers[%d]: invalid environment variable value", index)
			}
			key := variable.Name
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			if envNames[key] {
				return rpcError(-32602, "mcpServers[%d]: duplicate environment variable %q", index, variable.Name)
			}
			envNames[key] = true
			totalBytes += len(variable.Name) + len(variable.Value)
		}
		if totalBytes > maxMCPConfigBytes {
			return rpcError(-32602, "MCP server configuration exceeds %d bytes", maxMCPConfigBytes)
		}
	}
	return nil
}

// applyMCPServers replaces the MCP servers previously registered for ACP with
// the client-supplied list. It must run without an active turn.
func (s *server) applyMCPServers(ctx context.Context, sessionID string, request sessionRequest) *wireError {
	if s.sessionMCPConfigs == nil {
		s.sessionMCPConfigs = make(map[string][]controlruntime.MCPServerSpec)
	}
	if len(request.MCPServers) > 0 && !s.allowClientMCP {
		return rpcError(-32602, "client-supplied MCP servers are disabled; start with --allow-client-mcp only for trusted clients")
	}
	servers := make([]controlruntime.MCPServerSpec, 0, len(request.MCPServers))
	for _, server := range request.MCPServers {
		env := make(map[string]string, len(server.Env))
		for _, variable := range server.Env {
			env[variable.Name] = variable.Value
		}
		config := controlruntime.MCPServerConfig{
			Command: server.Command,
			Args:    append([]string(nil), server.Args...),
			Env:     env,
			Enabled: true,
		}
		servers = append(servers, controlruntime.MCPServerSpec{Name: server.Name, Config: config})
	}
	if err := s.backend.ReplaceMCPServers(ctx, mcpSource, servers); err != nil {
		return backendError("replace MCP servers", err)
	}
	s.sessionMCPConfigs[sessionID] = cloneMCPServerSpecs(servers)
	s.activeMCPSession = sessionID
	return nil
}

func (s *server) finishSessionSetup(ctx context.Context, sessionID string, request sessionRequest) *wireError {
	if err := s.applySessionConfig(sessionID); err != nil {
		return backendError("apply session config", err)
	}
	return s.applyMCPServers(ctx, sessionID, request)
}

// A failed load can replace the servers even when reloading the same session.
func (s *server) restoreSessionBinding(ctx context.Context, previous, owner string, serversReplaced bool) error {
	err := s.restoreSession(previous)
	if s.backend.CurrentSessionID() != previous {
		owner = ""
	}
	if !serversReplaced && s.activeMCPSession == owner {
		return err
	}
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if mcpErr := s.replaceSessionMCP(restoreCtx, owner); mcpErr != nil {
		s.activeMCPSession = "" // Retry the binding on the next prompt.
		return errors.Join(err, fmt.Errorf("restore session MCP servers: %w", mcpErr))
	}
	return err
}

func (s *server) activateSessionMCP(ctx context.Context, sessionID string) error {
	if s.activeMCPSession == sessionID {
		return nil
	}
	return s.replaceSessionMCP(ctx, sessionID)
}

func (s *server) replaceSessionMCP(ctx context.Context, sessionID string) error {
	if err := s.backend.ReplaceMCPServers(ctx, mcpSource, cloneMCPServerSpecs(s.sessionMCPConfigs[sessionID])); err != nil {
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
			return fmt.Errorf("active session is %q", current)
		}
		return nil
	}
	var restoreErr error
	if s.backend.CurrentSessionID() != previousID {
		if err := s.backend.ResumeSession(previousID); err != nil {
			restoreErr = fmt.Errorf("restore previous session %q: %w", previousID, err)
			if s.backend.CurrentSessionID() != previousID {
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
		cloned[i] = server
		cloned[i].Config.Args = append([]string(nil), server.Config.Args...)
		cloned[i].Config.Env = make(map[string]string, len(server.Config.Env))
		for key, value := range server.Config.Env {
			cloned[i].Config.Env[key] = value
		}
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

func (s *server) hasActiveTurn() bool {
	s.mu.Lock()
	// The admission path holds sessionMu, so another turn cannot be admitted
	// while we check a previous prompt whose cleanup deadline elapsed.
	for id, turn := range s.active {
		if !turn.awaitingSettlement {
			s.mu.Unlock()
			return true
		}
		runID := turn.runID
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		err := s.backend.WaitRun(ctx, runID)
		cancel()
		if err != nil {
			return true
		}
		s.mu.Lock()
		delete(s.active, id)
	}
	s.mu.Unlock()
	return false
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
