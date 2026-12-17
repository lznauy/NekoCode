package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nekocode/internal/attachment"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	toolcore "nekocode/tools/core"
	"nekocode/tools/workspace"
)

type sessionOutput struct {
	id, dir string
	mixed   bool
	store   *toolcore.OutputStore
}

// A different role or mixed history can change access within the same session.
func (out *sessionOutput) bind(id string, role types.RoleIdentity, mixed bool) (bool, error) {
	dir := ""
	if id != "" {
		var err error
		dir, err = session.RoleOutputDir(id, role)
		if err != nil {
			return false, err
		}
	}
	if out.store != nil && out.id == id && out.dir == dir && out.mixed == mixed {
		return false, nil
	}
	*out = sessionOutput{id: id, dir: dir, mixed: mixed, store: toolcore.NewOutputStore(dir)}
	return true, nil
}

// A reload can add images without changing the session or role.
func (b *Bot) bindSessionResources(reloaded bool) {
	s := &b.sessions
	if s.store == nil {
		return
	}
	id := s.store.CurrentID()
	var actor types.MessageActor
	var mixed bool
	if s.ctxMgr != nil {
		actor, mixed = s.ctxMgr.RoleState()
	}
	sameSession := s.output.id == id
	changed, err := s.output.bind(id, actor.RoleIdentity, mixed)
	if err != nil {
		logger.Log("bind session output: %v", err)
		return
	}
	if s.ctxMgr != nil {
		s.ctxMgr.SetOutputStore(s.output.store)
	}
	if b.ag != nil {
		b.ag.Executor().ExecutionState().OutputStore = s.output.store
	}
	if b.policy != nil {
		b.policy.SetSessionID(id)
	}
	if b.toolbox == nil {
		return
	}
	ws := b.toolbox.Workspace()
	if changed && sameSession {
		ws.DropSession(id)
	}
	b.toolbox.SetSessionID(id)
	if id == "" {
		return
	}
	if _, err := ws.AddSessionRoot(s.output.dir, workspace.AccessReadOnly); err != nil {
		logger.Log("tool output: restore session access: %v", err)
	}
	wholeDirectory := b.role.declared == nil && !mixed
	if wholeDirectory || (changed || reloaded) && actor.ID != "" {
		if err := s.restoreImageAccess(ws, actor.RoleIdentity, wholeDirectory); err != nil {
			logger.Log("attachment: restore session access %s: %v", id, err)
		}
	}
}

// The caller supplies a private batch of managed paths. Resolve every file
// before granting any access. Host-recorded paths keep their original spelling.
func grantSessionImages(ws *workspace.Manager, id string, paths []string) error {
	for i, path := range paths {
		canonical, err := attachment.CanonicalSessionFile(id, path)
		if err != nil {
			return err
		}
		paths[i] = canonical
	}
	return ws.AllowOutputFiles(paths)
}

func grantRunImages(ws *workspace.Manager, id string, images []types.MessageImage) error {
	dir, err := attachment.ImageDir(id)
	if err != nil {
		return err
	}
	var paths []string
	for _, image := range images {
		if filepath.Dir(image.Path) == dir {
			paths = append(paths, image.Path)
		}
	}
	return grantSessionImages(ws, id, paths)
}

// Steering can reference non-session images only when the current workspace
// already permits reading them. Never turn those references into new grants.
func grantSteeredImages(ws *workspace.Manager, id string, images []protocol.ImageAttachment) error {
	dir, err := attachment.ImageDir(id)
	if err != nil {
		return err
	}
	var paths []string
	for _, image := range images {
		if filepath.Dir(image.Path) == dir {
			paths = append(paths, image.Path)
		} else if _, _, allowed, err := ws.CheckRead(image.Path); err != nil || !allowed {
			return fmt.Errorf("image attachment %q is unavailable in the current workspace", image.Label)
		}
	}
	return grantSessionImages(ws, id, paths)
}

// Restricted or mixed sessions restore only host-recorded references from
// this role revision. Text and user-provided paths confer no access.
func (s *sessionState) restoreImageAccess(ws *workspace.Manager, owner types.RoleIdentity, wholeDirectory bool) error {
	id := s.output.id
	dir, err := attachment.ImageDir(id)
	if err != nil {
		return err
	}
	if wholeDirectory {
		_, err = ws.AddSessionRoot(dir, workspace.AccessReadOnly)
		return err
	}
	paths := make(map[string]bool)
	err = s.store.ActiveTranscript(s.ctxMgr).Walk(context.Background(), func(msg types.Message) error {
		if msg.Role != "user" || msg.Source != "user" || msg.Actor.RoleIdentity != owner {
			return nil
		}
		for _, image := range msg.Images {
			paths[image.Path] = true
		}
		for _, path := range msg.ToolImagePaths {
			paths[path] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	for path := range paths {
		if filepath.Dir(path) != dir {
			continue
		}
		if err := grantSessionImages(ws, id, []string{path}); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Log("attachment: skipped unavailable session image: %v", err)
		}
	}
	return nil
}
