package interaction

import (
	"strings"
	"testing"

	"nekocode/internal/i18n"
)

func TestToolBriefParsesJSONToolArgs(t *testing.T) {
	if got := ToolBrief("edit", `{"path":"/tmp/a.go","oldString":"a","newString":"b"}`); got != "/tmp/a.go" {
		t.Fatalf("edit args = %q, want path", got)
	}
	if got := ToolBrief("shell", `{"command":"go test ./..."}`); got != "go test ./..." {
		t.Fatalf("shell args = %q, want command", got)
	}
	if got := ToolBrief("task", `{"profile":"explore","skills":["check"],"prompt":"review policy"}`); got != "explore + [check] · review policy" {
		t.Fatalf("task args = %q, want profile and prompt", got)
	}
}

func TestToolBriefReadLineRange(t *testing.T) {
	got := ToolBrief("read", `{"path":"/tmp/a.go","startLine":10,"endLine":20}`)
	if got != "/tmp/a.go 10-20" {
		t.Fatalf("read args = %q, want path with line range", got)
	}
}

func TestToolBriefProcessActions(t *testing.T) {
	if got := ToolBrief("process", `{"action":"list"}`); got != "managed processes" {
		t.Fatalf("process list args = %q, want managed processes", got)
	}
	if got := ToolBrief("process", `{"action":"wait","task":"download"}`); got != "download" {
		t.Fatalf("process wait args = %q, want download", got)
	}
	if got := ToolAction("process", `{"action":"watch","task":"listener","event":"output"}`); got != "watch" {
		t.Fatalf("process watch action = %q, want watch", got)
	}
	if got := ToolAction("edit", `{"path":"/tmp/a.go"}`); got != "" {
		t.Fatalf("non-shell action = %q, want empty", got)
	}
}

func TestToolBriefKeepsPairSyntax(t *testing.T) {
	if got := ToolBrief("edit", `path=/tmp/a.go,oldString=a,newString=b`); got != "/tmp/a.go" {
		t.Fatalf("edit args = %q, want path", got)
	}
}

func TestToolBriefUnquotesBashCommandPreview(t *testing.T) {
	got := ToolBrief("shell", `command="echo \"Hello from bash! Current directory: $(pwd)\" && date"`)
	want := `echo "Hello from bash! Current directory: $(pwd)" && date`
	if got != want {
		t.Fatalf("shell args = %q, want %q", got, want)
	}
}

func TestToolBriefKeepsLiteralShellEscapesInJSON(t *testing.T) {
	raw := `{"command":"echo a\\\\b"}`
	if got := ToolBrief("shell", raw); got != `echo a\\b` {
		t.Fatalf("structured command was unescaped twice: %q", got)
	}
}

func TestToolBriefKeepsFullLongShellCommand(t *testing.T) {
	cmd := `go test ./client/tui/... ./adapter/... ./runtime/... ./tools/... ./agent/... ./provider/... ./session/... ./extension/...`
	got := ToolBrief("shell", `{"command":"`+cmd+`"}`)
	if got != cmd {
		t.Fatalf("shell args should keep full command:\ngot  %q\nwant %q", got, cmd)
	}
}

func TestToolBriefTodoWrite(t *testing.T) {
	got := ToolBrief("todo_write", `{"todos":[{"content":"a","status":"completed","result":"checked"},{"content":"b","status":"pending"}]}`)
	if got != "2 items" {
		t.Fatalf("todo_write args = %q, want 2 items", got)
	}
	if label := ToolBrief("子任务未完成", "前端核心逻辑优化 · 第 2 轮"); label != "前端核心逻辑优化 · 第 2 轮" {
		t.Fatalf("subtask label = %q", label)
	}
}

func TestTaskBatchBriefAvoidsTrailingDot(t *testing.T) {
	if got := ToolBrief("task_batch", `{"profile":"builtin/explore","items":[{"id":"a","input":"x"},{"id":"b","input":"y"}]}`); got != "builtin/explore · 2 items" {
		t.Fatalf("ToolBrief(task_batch) = %q", got)
	}
	if got := ToolActivityBrief("task_batch", `{"profile":"builtin/explore","items":[{"id":"a","input":"x"},{"id":"b","input":"y"}]}`, i18n.Chinese); got != "builtin/explore · 2 项" {
		t.Fatalf("ToolActivityBrief(task_batch) = %q", got)
	}
	if got := ToolBrief("task", `{"profile":"builtin/explore"}`); got != "builtin/explore" {
		t.Fatalf("ToolBrief(task without prompt) = %q", got)
	}
}

func TestToolBriefPreservesFormattedValues(t *testing.T) {
	for _, tc := range []struct{ tool, args, want string }{
		{"edit", `path="C:\\work\\a,b.go",oldString=x`, `C:\work\a,b.go`},
		{"shell", `command=type \\server\share\readme`, `type \\server\share\readme`},
		{"shell", "command=`date`", "`date`"},
		{"read", "path=\"a,\nb\"", "a,\nb"},
	} {
		if got := ToolBrief(tc.tool, tc.args); got != tc.want {
			t.Errorf("ToolBrief(%q, %q) = %q, want %q", tc.tool, tc.args, got, tc.want)
		}
	}
}

func TestToolBriefKeepsExactStructuredNumbers(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{`{"id":9007199254740993}`, "9007199254740993"},
		{`{"ids":[1,9007199254740993]}`, "[1 9007199254740993]"},
		{`{"id":1e400}`, "1e400"},
	} {
		if got := ToolBrief("lookup", tc.args); got != tc.want {
			t.Errorf("summary for %s = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestCustomToolBriefUsesStableVisibleArgument(t *testing.T) {
	for _, input := range []string{
		`{"z":"later","a":"first","_preview":"internal"}`,
		`z=later,a=first,_sub_callback=internal`,
		`a=,z=first`,
		`{"a":"   ","z":"first"}`,
	} {
		for range 32 {
			if got := ToolBrief("custom", input); got != "first" {
				t.Fatalf("summary for %q = %q", input, got)
			}
		}
	}
}

func TestActivityBriefForEmptySummary(t *testing.T) {
	for _, tc := range []struct{ tool, args, zh, en string }{
		{"task_list", "{ \n }", "列出当前会话的任务", "List tasks in this session"},
		{"task_list", `{"query":"git"}`, "git", "git"},
		{"task_list", `{"limit":100}`, "列出当前会话的任务", "List tasks in this session"},
		{"task_list", "limit=100, status=running", "running", "running"},
		{"agent_profiles", "{}", "列出可用角色", "List available roles"},
		{"agent_profiles", "null", "列出可用角色", "List available roles"},
		{"custom", "{}", "—", "—"},
		{"task_submit", "", "—", "—"},
		{"task_submit", `{"resume_id":"example"}`, "查看参数详情", "View arguments"},
		{"task_submit", `{"title":`, "查看参数详情", "View arguments"},
	} {
		for lang, want := range map[i18n.Language]string{i18n.Chinese: tc.zh, i18n.English: tc.en} {
			if got := ToolActivityBrief(tc.tool, tc.args, lang); got != want {
				t.Errorf("%s(%s), %s: got %q, want %q", tc.tool, tc.args, lang, got, want)
			}
		}
	}
}

func TestActivityPreviewKeepsWordAndRuneBoundaries(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"  语法\t\n\x1b[31m警告\x1b[0m　 2 条\r ", "语法 警告 2 条"},
		{"  \t\r  ", ""},
		{strings.Repeat("字", 159) + " two", strings.Repeat("字", 159) + " "},
		{strings.Repeat("字", 160) + " two", strings.Repeat("字", 160)},
		{"one " + strings.Repeat("猫", 2048), "one " + strings.Repeat("猫", 156)},
	} {
		if got := ActivityPreview(tc.input); got != tc.want {
			t.Fatalf("activity preview %q, want %q", got, tc.want)
		}
	}
}
