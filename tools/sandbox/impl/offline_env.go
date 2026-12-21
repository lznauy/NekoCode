package impl

import "path/filepath"

type envDefault struct {
	key       string
	value     string
	skipIfSet string // Optional companion env var that counts as an explicit override.
}

// offlineEnvDefaults centralizes non-destructive offline/non-interactive
// defaults shared by Linux sandboxes and read-only inspection runs.
// User-supplied values always win, and security/policy checks (such as pnpm's
// trustLockfile) or behavior-altering flags (such as CI=true) are excluded.
var offlineEnvDefaults = []envDefault{
	// Git
	{key: "GIT_TERMINAL_PROMPT", value: "0"},
	{key: "GIT_OPTIONAL_LOCKS", value: "0"},
	// Python
	{key: "PYTHONDONTWRITEBYTECODE", value: "1"},
	{key: "UV_OFFLINE", value: "1"},
	// Rust
	{key: "CARGO_NET_OFFLINE", value: "true"},
	// Node / JS package managers
	{key: "COREPACK_ENABLE_DOWNLOAD_PROMPT", value: "0"},
	{key: "npm_config_update_notifier", value: "false"},
	{key: "npm_config_audit", value: "false"},
	{key: "npm_config_fund", value: "false"},
	{key: "pnpm_config_verify_deps_before_run", value: "false", skipIfSet: "npm_config_verify_deps_before_run"},
	// Telemetry opt-outs for common CLIs
	{key: "NEXT_TELEMETRY_DISABLED", value: "1"},
	{key: "DOTNET_CLI_TELEMETRY_OPTOUT", value: "1"},
}

// applyWritableToolEnv redirects standard cache/state directories into dir and
// applies offlineEnvDefaults when offline is true.
func applyWritableToolEnv(env []string, dir string, offline bool) []string {
	env = setEnv(env, "XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	env = setEnvDefault(env, "XDG_STATE_HOME", filepath.Join(dir, "state"))
	env = setEnv(env, "GOCACHE", filepath.Join(dir, "cache", "go-build"))
	env = setEnvDefault(env, "pnpm_config_state_dir", filepath.Join(dir, "pnpm-state"))
	if offline {
		env = applyOfflineDefaults(env)
	}
	return env
}

func applyOfflineDefaults(env []string) []string {
	for _, entry := range offlineEnvDefaults {
		if entry.skipIfSet != "" && hasEnv(env, entry.skipIfSet) {
			continue
		}
		env = setEnvDefault(env, entry.key, entry.value)
	}
	return env
}
