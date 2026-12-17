// Package rolecmd provides offline role discovery for the CLI entry points.
package rolecmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"nekocode/extension/roles"
	core "nekocode/internal/app"
	"nekocode/internal/text"
)

func Run(ctx context.Context, args []string, out io.Writer) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if (len(args) == 1 || len(args) == 2 && args[1] == "--json") && args[0] == "list" {
		return listRoles(cwd, out, len(args) == 2)
	}
	if (len(args) == 2 || len(args) == 4 && args[2] == "--as") && args[0] == "inspect" {
		entry := "main"
		if len(args) == 4 {
			entry = args[3]
		}
		result, err := core.InspectRole(ctx, cwd, args[1], entry)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, text.NormalizeTerminalOutput(result))
		return err
	}
	if len(args) >= 3 && (args[0] == "mcp-approve" || args[0] == "mcp-login" || args[0] == "mcp-logout") {
		opt := core.RoleMCPOptions{Entry: "main"}
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		switch args[0] {
		case "mcp-approve":
			flags.StringVar(&opt.Entry, "as", opt.Entry, "main or delegated")
			flags.StringVar(&opt.Fingerprint, "fingerprint", "", "approve this exact launch")
		case "mcp-login":
			flags.StringVar(&opt.Scope, "scope", "", "space-separated OAuth scopes requested by the service")
			flags.StringVar(&opt.ResourceMetadata, "resource-metadata", "", "protected resource metadata URL from the scope challenge")
		}
		if err := flags.Parse(args[3:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("unexpected arguments to %s", args[0])
		}
		opt.ShowURL = func(url string) {
			_, _ = fmt.Fprintf(out, "Open in browser: %s\n", text.NormalizeTerminalOutput(url))
		}
		result, err := core.RoleMCPAction(ctx, cwd, args[1], args[2], args[0], opt)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, text.NormalizeTerminalOutput(result))
		return err
	}
	return fmt.Errorf("usage: role list [--json] | role inspect <id> [--as main|delegated] | role mcp-approve <id> <service> [--as main|delegated] [--fingerprint HASH] | role mcp-login <id> <source>/<service> [--scope SCOPES] [--resource-metadata URL] | role mcp-logout <id> <source>/<service>")
}

type packageEntry struct {
	ID           string `json:"id"`
	Description  string `json:"description"`
	Source       string `json:"source"`
	Main         bool   `json:"main"`
	Delegated    bool   `json:"delegated"`
	RequiredRole string `json:"required_role,omitempty"`
	path         string
}

func listRoles(cwd string, out io.Writer, asJSON bool) error {
	catalog := roles.Discover(cwd)
	var listing strings.Builder
	entries := make([]packageEntry, 0, len(catalog.Profiles))
	packages := make(map[string][]packageEntry)
	for _, profile := range catalog.Profiles {
		file := profile.Package.Manifest
		source, _, _ := strings.Cut(file.ID, "/")
		entry := packageEntry{ID: file.ID, Description: file.Description, Source: source, Main: profile.CheckMain() == nil, Delegated: true, RequiredRole: string(profile.RequiredRole), path: file.Path}
		entries = append(entries, entry)
		if !entry.Main {
			source = "super"
		}
		packages[source] = append(packages[source], entry)
	}
	if asJSON {
		return json.NewEncoder(out).Encode(struct {
			Roles  []packageEntry    `json:"roles"`
			Errors map[string]string `json:"errors"`
		}{entries, catalog.Errors})
	}
	total, super := len(catalog.Profiles), len(packages["super"])
	fmt.Fprintf(&listing, "Roles: %d total (Standard: %d, Super: %d)\n", total, total-super, super)
	for _, group := range []struct{ key, label string }{
		{"builtin", "Standard builtin packages"}, {"user", "Standard user packages"}, {"project", "Standard project packages"}, {"super", "Super built-in"},
	} {
		files := packages[group.key]
		fmt.Fprintf(&listing, "\n%s (%d)\n", group.label, len(files))
		for _, file := range files {
			fmt.Fprintf(&listing, "  %s\t%s\t%s\n", file.ID, file.Description, file.path)
		}
	}
	if len(catalog.Errors) > 0 {
		fmt.Fprintf(&listing, "\nDiscovery errors (%d)\n", len(catalog.Errors))
		for _, id := range slices.Sorted(maps.Keys(catalog.Errors)) {
			fmt.Fprintf(&listing, "  %s\t%s\n", id, catalog.Errors[id])
		}
	}
	_, err := io.WriteString(out, text.NormalizeTerminalOutput(listing.String()))
	return err
}
