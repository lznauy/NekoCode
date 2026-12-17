package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/internal/secrets"
	"nekocode/protocol"
	"nekocode/tools/permission"
)

// RoleLaunch identifies the actor and project that will start a stdio service.
type RoleLaunch struct {
	Project, Manifest, Role, Service, Entry string
	ManifestDigest                          [32]byte
}

const roleLaunchTool = "role_mcp_start"

type launchDefinition struct {
	executable     string
	entry          string
	singleUse      bool
	fingerprint    string
	implementation string
}

type launchApproval struct {
	RoleLaunch
	launchDefinition
	once atomic.Bool
}

// An interpreter can locate code that is absent from its own executable.
var scriptInterpreter = regexp.MustCompile(`^(python(w)?|pypy|node(js)?|ruby|perl|php|lua(jit)?|rscript|julia|bash|dash|ksh|zsh|sh|fish|tclsh|wish|pwsh|powershell)([0-9.]+)?$`)

func scriptEntry(cfg ServerConfig, exe string) (string, bool) {
	interpreter := false
	for _, command := range []string{cfg.Command, exe} {
		name := strings.TrimSuffix(strings.ToLower(filepath.Base(command)), ".exe")
		switch name {
		case "env", "cmd", "wscript", "cscript", "java", "go", "dotnet", "npx", "npm", "pnpm", "yarn", "uv", "uvx", "pipx", "bun", "deno", "cargo", "tsx", "ts-node":
			return "", true // wrappers, package resolution and module invocations
		}
		interpreter = interpreter || scriptInterpreter.MatchString(name)
	}
	if len(cfg.Args) == 0 {
		return "", interpreter
	}
	first := cfg.Args[0]
	if interpreter && first != "" && !strings.HasPrefix(first, "-") {
		entry := first
		if !filepath.IsAbs(entry) {
			entry = filepath.Join(cfg.CWD, entry)
		}
		info, err := os.Stat(entry)
		if err == nil && info.Mode().IsRegular() {
			return entry, false
		}
	}
	// The executable was resolved and hashed, including for PATH lookups.
	// A positional subcommand or a value-bearing switch can select other code.
	if interpreter {
		return "", true
	}
	for _, arg := range cfg.Args {
		if !strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
			return "", true
		}
	}
	return "", false
}

func hashLaunchFile(ctx context.Context, path string) (string, error) {
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return "", err
	}
	defer cleanup.Close(file)
	cancel := context.AfterFunc(ctx, func() { _ = file.Close() })
	defer cancel()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), ctx.Err()
}

// Inspect the same executable exec.Command would use. Keep the resolved path
// for the actual launch so a subsequent PATH lookup cannot select another file.
func (scope RoleLaunch) inspect(ctx context.Context, cfg ServerConfig) (launchDefinition, error) {
	command := cfg.Command
	if !filepath.IsAbs(command) && filepath.Base(command) != command {
		var err error
		command, err = filepath.Abs(filepath.Join(cfg.CWD, command))
		if err != nil {
			return launchDefinition{}, err
		}
	}
	exe, err := exec.LookPath(command)
	if err != nil {
		return launchDefinition{}, err
	}
	exe, err = fs.CanonicalPath(exe)
	if err != nil {
		return launchDefinition{}, err
	}
	binary, err := hashLaunchFile(ctx, exe)
	if err != nil {
		return launchDefinition{}, err
	}
	entry, singleUse := scriptEntry(cfg, exe)
	var scriptHash string
	if entry != "" {
		entry, err = fs.CanonicalPath(entry)
		if err != nil {
			return launchDefinition{}, err
		}
		scriptHash, err = hashLaunchFile(ctx, entry)
		if err != nil {
			return launchDefinition{}, err
		}
	}
	raw, err := json.Marshal([]any{scope, cfg.Command, cfg.Args, cfg.Env, cfg.CWD, exe, binary, entry, scriptHash, singleUse})
	if err != nil {
		return launchDefinition{}, err
	}
	// Method and history identity follows the actual implementation. The
	// separate startup approval above also includes the raw role manifest.
	files, err := json.Marshal([]string{exe, binary, entry, scriptHash})
	if err != nil {
		return launchDefinition{}, err
	}
	return launchDefinition{executable: exe, entry: entry, singleUse: singleUse, fingerprint: fmt.Sprintf("%x", sha256.Sum256(raw)), implementation: fmt.Sprintf("%x", sha256.Sum256(files))}, nil
}

func (scope RoleLaunch) preview(cfg ServerConfig, def launchDefinition) string {
	message := fmt.Sprintf("Role %q (%s), service %q\nExecutable %q, args %q\nWorking directory %q, environment overrides %q\nProject %q\nManifest %q",
		scope.Role, scope.Entry, scope.Service, def.executable, cfg.Args, cfg.CWD, slices.Sorted(maps.Keys(cfg.Env)), scope.Project, scope.Manifest)
	if def.entry != "" {
		message += fmt.Sprintf("\nScript entry %q (content pinned)", def.entry)
	}
	if def.singleUse {
		message += "\nOne launch only: this command resolves its implementation at runtime."
	}
	return secrets.Redact(message)
}

func (scope RoleLaunch) Approve(ctx context.Context, cfg ServerConfig, expected string) (string, error) {
	def, err := scope.inspect(ctx, cfg)
	if err != nil {
		return "", err
	}
	preview := scope.preview(cfg, def)
	if expected == "" {
		return preview + "\nFingerprint: " + def.fingerprint + "\n", nil
	}
	if def.fingerprint != expected {
		return "", fmt.Errorf("launch definition changed; review its current fingerprint")
	}
	store := permission.NewStore(scope.Project)
	if def.singleUse {
		return preview + "\nApproved for one launch.\n", store.ApproveNextRoleLaunch(def.fingerprint)
	}
	return preview + "\nApproved.\n", store.RememberRoleLaunch(def.fingerprint)
}

func (scope RoleLaunch) Authorize(ctx context.Context, cfg ServerConfig, confirm protocol.ConfirmFunc) (ServerConfig, error) {
	def, err := scope.inspect(ctx, cfg)
	if err != nil {
		return cfg, err
	}
	pin := &launchApproval{RoleLaunch: scope, launchDefinition: def}
	store := permission.NewStore(scope.Project)
	var remembered bool
	if def.singleUse {
		remembered, err = store.TakeNextRoleLaunch(def.fingerprint)
		pin.once.Store(remembered)
	} else {
		remembered, err = store.AllowsRoleLaunch(def.fingerprint)
	}
	if err != nil {
		return cfg, err
	}
	if !remembered {
		fail := fmt.Errorf("stdio startup has no approval; review with role mcp-approve %q %q --as %s", scope.Role, scope.Service, scope.Entry)
		if confirm == nil {
			return cfg, fail
		}
		preview := scope.preview(cfg, def)
		approval := &protocol.ApprovalContext{Source: "role", Reason: "以宿主身份运行角色 MCP。\n" + preview, Scope: protocol.ApprovalScopeOnce}
		if !def.singleUse {
			approval.Scope = protocol.ApprovalScopeProject
			approval.RememberWorkspace = scope.Project
			approval.RememberRules = []protocol.ApprovalRememberRule{{Tool: roleLaunchTool, Specifier: def.fingerprint}}
		}
		request := protocol.NewApprovalRequest(roleLaunchTool, map[string]any{"command": secrets.Redact(fmt.Sprintf("%q", append([]string{def.executable}, cfg.Args...)))}, protocol.ConfirmKindPermission, approval)
		request.CallID = uuid.NewString()
		request.Done = ctx.Done()
		reply := confirm(request)
		if err := ctx.Err(); err != nil {
			return cfg, err
		}
		if !reply.Allowed || reply.Cancelled {
			return cfg, fail
		}
		if reply.Remember && !def.singleUse {
			if err := store.RememberRoleLaunch(def.fingerprint); err != nil {
				return cfg, err
			}
		} else {
			pin.once.Store(true)
		}
	}
	cfg.launch = pin
	return cfg, nil
}

func (a *launchApproval) checkExecutable(ctx context.Context, cfg ServerConfig) (string, error) {
	def, err := a.inspect(ctx, cfg)
	if err != nil {
		return "", err
	}
	if def.fingerprint != a.fingerprint {
		return "", fmt.Errorf("role MCP launch definition changed; review %q again", a.Service)
	}
	if !a.once.Swap(false) {
		if def.singleUse {
			return "", fmt.Errorf("role MCP startup requires a new approval for %q", a.Service)
		}
		allowed, err := permission.NewStore(a.Project).AllowsRoleLaunch(def.fingerprint)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", fmt.Errorf("role MCP startup requires a new approval for %q", a.Service)
		}
	}
	return def.executable, nil
}
