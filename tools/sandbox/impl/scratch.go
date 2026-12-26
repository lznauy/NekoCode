package impl

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed browser-check.mjs
var browserCheckSource string

// commandEnvironment changes only sandbox commands. Shell exports still take
// precedence; the user's HOME and module cache configuration are preserved.
func commandEnvironment(env []string, profile Profile) []string {
	directory := scratchAccessPath(profile)
	if directory == "" {
		return env
	}
	env = append([]string(nil), env...)
	env = setEnv(env, "NEKOCODE_SCRATCH", directory)
	// Supply the embedded helper afresh for each command across permission grants.
	env = setEnv(env, "NEKOCODE_BROWSER_CHECK", browserCheckSource)
	// Headless Chrome creates its temporary profile beneath the config root.
	env = setEnv(env, "CHROME_CONFIG_HOME", filepath.Join(directory, "chrome-config"))
	return applyWritableToolEnv(env, directory, profile.isOffline())
}

func hasEnv(env []string, k string) bool {
	prefix := k + "="
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

func setEnvDefault(env []string, k, v string) []string {
	if hasEnv(env, k) {
		return env
	}
	return append(env, k+"="+v)
}

// Host-side setup can address the pinned directory directly on Linux via /proc.
// Non-Linux platforms (such as macOS) have no /proc filesystem and use ScratchDir.
func scratchAccessPath(profile Profile) string {
	if runtime.GOOS == "linux" && profile.ScratchFile != nil {
		return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), profile.ScratchFile.Fd())
	}
	return profile.ScratchDir
}

// setEnv replaces (or appends) the value of env key k in the KEY=VAL list.
func setEnv(env []string, k, v string) []string {
	prefix := k + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + v
			return env
		}
	}
	return append(env, prefix+v)
}
