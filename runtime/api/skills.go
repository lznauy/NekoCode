package api

// SkillManagementView is the extension management projection exposed by a
// Runner.
type SkillManagementView struct {
	Skills []SkillView     `json:"skills"`
	MCP    []MCPServerView `json:"mcp"`
}

type SkillView struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Dir         string   `json:"dir,omitempty"`
	Files       []string `json:"files,omitempty"`
	Loaded      bool     `json:"loaded"`
	Source      string   `json:"source"`
	SourceKind  string   `json:"sourceKind"`
}

type MCPServerView struct {
	URL       string   `json:"url,omitempty"`
	AuthURL   string   `json:"authUrl,omitempty"`
	Name      string   `json:"name"`
	Source    string   `json:"source"`
	Command   string   `json:"command"`
	Args      []string `json:"args,omitempty"`
	Enabled   bool     `json:"enabled"`
	Status    string   `json:"status,omitempty"`
	Error     string   `json:"error,omitempty"`
	ToolCount int      `json:"toolCount,omitempty"`
}
