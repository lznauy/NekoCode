package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"nekocode/agent/policy"
	"nekocode/internal/secrets"
	"nekocode/internal/testutil"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

func TestComposeOversizedResultPreview(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, map[string]string{"value": "answer=42"}), nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read"})
	result := composeResult(a, t.Context(), `const value=tools.read("value").split("1:")[1].trim();
		String.prototype.slice=()=>{tools.read("value"); throw Error("guest formatter")};
		JSON.stringify=()=>{throw Error("guest quote")};
		return "begin"+"界".repeat(1000)+"hidden-middle"+"界".repeat(1000)+"\0"+value;`)
	if result.Output != "" || !strings.Contains(result.Error, "4096 bytes") || !strings.Contains(result.Error, "middle omitted") || !strings.Contains(result.Error, "begin") || !strings.Contains(result.Error, `\u0000answer=42`) || strings.Contains(result.Error, "hidden-middle") || len(result.Error) > 4096 || len(result.Evidence.Children) != 1 {
		t.Fatalf("oversized result: %+v", result)
	}
	for _, tc := range []struct {
		code string
		size int
	}{{`return "a".repeat(4096)`, 4096}, {`return "界".repeat(1365)+"x"`, 4096}} {
		got := composeResult(a, t.Context(), tc.code)
		if got.Error != "" || len(got.Output) != tc.size {
			t.Fatalf("boundary: %q, bytes %d", got.Error, len(got.Output))
		}
	}
	// Host bridge argument errors must not reveal or preview oversized requests.
	got := composeResult(a, t.Context(), `return tools.read("private-prefix"+"a".repeat(33000))`)
	if got.Error == "" || strings.Contains(got.Error, "private-prefix") || strings.Contains(got.Error, "middle omitted") || len(got.Evidence.Children) != 0 {
		t.Fatalf("oversized argument: %+v", got)
	}
}

func TestComposeSavedResult(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read", "grep"})
	save := func(code string, flag any) core.ToolCallResult {
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "save", Name: "compose", Args: map[string]any{"code": code, "save_result": flag}}}, nil)
		return rs[0]
	}
	r := save(`return "a".repeat(3000)+"\nrelease=蓝\u0000x\n"+"b".repeat(3000)`, true)
	if !strings.Contains(r.Output, "use grep") || r.Error != "" || r.Artifact.Path == "" || r.Artifact.Incomplete || len(r.EffectiveOutput()) > 768 || strings.Contains(r.Output, "release=") {
		t.Fatalf("%+v", r)
	}
	full, err := os.ReadFile(r.Artifact.Path)
	if err != nil || string(full) != strings.Repeat("a", 3000)+"\nrelease=蓝\x00x\n"+strings.Repeat("b", 3000) {
		t.Fatalf("full artifact, length %d: %v", len(full), err)
	}
	if err := core.NewOutputStore(t.TempDir()).CheckArtifact(r.Artifact); err == nil {
		t.Fatal("foreign store accepted artifact")
	}
	// Use normal text for the range read: the read tool treats an embedded NUL as binary.
	r = save(`return "a".repeat(3000)+"\nrelease=蓝\n"+"b".repeat(3000)`, true)
	path, _ := json.Marshal(r.Artifact.Path)
	read := composeResult(a, t.Context(), "return tools.read({path:"+string(path)+",startLine:2,endLine:2})")
	if read.Error != "" || !strings.Contains(read.Output, "2:release=蓝") || len(read.Evidence.Children) != 1 {
		t.Fatalf("read: %+v", read)
	}
	// Search the same actor-owned file through the native tool and the compose bridge.
	_, results, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{
		ID: "find", Name: "grep", Args: map[string]any{"path": r.Artifact.Path, "pattern": "^release="},
	}}, nil)
	inner := composeResult(a, t.Context(), "return tools.grep('^release=',"+string(path)+")")
	for _, found := range []core.ToolCallResult{results[0], inner} {
		if found.Error != "" || strings.TrimSpace(found.Output) != "2:release=蓝" {
			t.Fatalf("artifact search: %+v", found)
		}
	}
	a.Executor().RestrictToRole([]string{"compose", "read"})
	readOnly := save(`return "x".repeat(4097)`, true)
	if readOnly.Error != "" || strings.Contains(readOnly.Output, "use grep") || !strings.Contains(readOnly.Output, "Read the referenced result") {
		t.Fatalf("unexpected read-only receipt: %+v", readOnly)
	}
	for _, tc := range []struct {
		code     string
		flag     any
		wantErr  bool
		wantFile bool
	}{
		{`return "x".repeat(4096)`, true, false, false},
		{`return "x".repeat(4097)`, false, true, false},
		{`return "x".repeat(262144)`, true, false, true},
		{`return "界".repeat(87382)`, true, true, false},
		{`return "x"`, "true", true, false},
	} {
		result := save(tc.code, tc.flag)
		if (result.Error != "") != tc.wantErr || (result.Artifact.Path != "") != tc.wantFile {
			t.Fatalf("%s: error %q, artifact %+v", tc.code, result.Error, result.Artifact)
		}
	}
}

func TestComposeAnswerAndRecord(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
	defer testutil.Cleanup(t, box.Close)
	installComposeTestRole(t, box, "", true, []string{"compose", "read", "grep"})
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read", "grep"})
	dir := t.TempDir()
	a.Executor().ExecutionState().OutputStore = core.NewOutputStore(dir)
	run := func(code string, save bool) core.ToolCallResult {
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "paired", Name: "compose", Args: map[string]any{"code": code, "save_result": save}}}, nil)
		return rs[0]
	}
	for _, tc := range []struct {
		code string
		save bool
	}{
		{`return {answer:"ok",record:"table"}`, false},
		{`return {answer:42,record:"table"}`, true},
		{`return {answer:"ok"}`, true},
		{`return {answer:"x".repeat(4097),record:"table"}`, true},
		{`return {answer:"ok",record:"界".repeat(87382)}`, true},
		{`return {answer:"ok",get record(){throw Error("record failed")}}`, true},
	} {
		r := run(tc.code, tc.save)
		if r.Error == "" || r.Artifact.Path != "" {
			t.Fatalf("invalid return accepted: %+v", r)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("validation wrote files: %v %v", files, err)
	}
	// Record-capable roles retain ordinary text semantics at the byte boundary.
	for _, size := range []int{4096, 4097} {
		plain := run(fmt.Sprintf(`return "x".repeat(%d)`, size), true)
		if plain.Error != "" || plain.Artifact.SavedRecord || (plain.Artifact.Path != "") != (size > 4096) {
			t.Fatalf("plain return %d: error=%s artifact=%+v", size, plain.Error, plain.Artifact)
		}
	}
	once := run(`let reads=0; return {
		get answer(){ if (++reads !== 1) throw Error("answer read twice"); return "first" },
		get record(){ if (++reads !== 2) throw Error("record read out of order"); return "second" }
	}`, true)
	if data, err := os.ReadFile(once.Artifact.Path); err != nil || string(data) != "second" || !strings.HasPrefix(once.Output, "first") {
		t.Fatalf("result fields must be read once in order: %+v, %v", once, err)
	}
	const secret = "compose-record-credential-example-abc123"
	secrets.Register(secret)
	r := run(`return {answer:"1/42",record:"C0001 1/42\nC0002 2/蓝\n`+secret+`"}`, true)
	if r.Error != "" || !strings.HasPrefix(r.Output, "1/42") || strings.Contains(r.Output, "C0002") || !strings.Contains(r.Output, "grep") {
		t.Fatalf("paired answer: %+v", r)
	}
	data, err := os.ReadFile(r.Artifact.Path)
	if err != nil || string(data) != "C0001 1/42\nC0002 2/蓝\n"+secrets.Replacement {
		t.Fatalf("record contents/redaction incorrect: %v", err)
	}
	path, _ := json.Marshal(r.Artifact.Path)
	got := composeResult(a, t.Context(), "return tools.grep('C0002',"+string(path)+")")
	if got.Error != "" || !strings.Contains(got.Output, "C0002 2/蓝") {
		t.Fatalf("search: %+v", got)
	}
	a.Executor().RestrictToRole([]string{"compose", "read"})
	r = run(`return {answer:"a".repeat(4096),record:"b".repeat(262144)}`, true)
	if r.Error != "" || len(r.Output) != 4096 || r.Artifact.Path == "" {
		t.Fatalf("boundary: %q", r.Error)
	}
	installComposeTestRole(t, box, "", false, []string{"compose", "read"})
	denied := run(`return {answer:"ok",record:"table"}`, true)
	if denied.Error == "" || denied.Artifact.Path != "" {
		t.Fatal("role switch retained record mode")
	}

}

// Prove the lookup path independently of whether a model chooses the object form.
func TestComposeRankRecordReuse(t *testing.T) {
	files := map[string]string{}
	for i, name := range []string{"invoice-a", "invoice-b", "paid-a", "paid-b"} {
		amounts := map[string]int{}
		for k := 0; k < 160; k++ {
			id := fmt.Sprintf("C%04d", k)
			amounts[id] = 100 + i
			if i == 0 {
				amounts[id] += k
			}
		}
		b, err := json.Marshal(amounts)
		if err != nil {
			t.Fatal(err)
		}
		files[name+".json"] = string(b)
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
	defer testutil.Cleanup(t, box.Close)
	installComposeTestRole(t, box, "", true, []string{"compose", "read", "grep"})
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read", "grep"})
	const calc = `const [ia,ib,pa,pb]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(n+".json"));
const rows=Object.keys(ia).map(id=>({id,d:ia[id]+ib[id]-pa[id]-pb[id]})).sort((a,b)=>b.d-a.d);
const record=rows.map((r,k)=>r.id+" "+(k+1)+"/"+r.d);
`
	paired := calc + `return {answer:record[0].split(" ")[1],record:record.join("\n")};`
	_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "rank", Name: "compose", Args: map[string]any{"code": paired, "save_result": true}}}, nil)
	r := rs[0]
	if r.Error != "" || !strings.HasPrefix(r.Output, "1/155\n") || strings.Contains(r.Output, "C0159") || len(r.Evidence.Children) != 4 {
		t.Fatalf("first turn: %+v", r)
	}
	data, err := os.ReadFile(r.Artifact.Path)
	if err != nil {
		t.Fatal(err)
	}
	expected := make([]string, 160)
	for k := 0; k < 160; k++ {
		expected[k] = fmt.Sprintf("C%04d %d/%d", 159-k, k+1, 155-k)
	}
	if string(data) != strings.Join(expected, "\n") {
		t.Fatal("incomplete ranking")
	}
	// Recover a missing rank using the sorted rows already in this VM.
	paired = calc + `
const table = rows.map(r=>({customer:r.id, difference:r.d}));
try { tools.tsv(table); throw Error("missing rank was accepted") }
catch(e) { if (!String(e).includes("rank at row 1")) throw e; table.forEach((r,k)=>r.rank=k+1) }
return {answer:"1/"+table[0].difference,record:tools.tsv(table)}`
	const hdr = "customer\trank\tdifference"
	_, retried, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "tsv", Name: "compose", Args: map[string]any{"code": paired, "save_result": true, "record_header": hdr}}}, nil)
	fixed := retried[0]
	if fixed.Error != "" || len(fixed.Evidence.Children) != 4 {
		t.Fatalf("expected one pass over four ledgers, got %+v", fixed)
	}
	body, err := os.ReadFile(fixed.Artifact.Path)
	if err != nil || string(body) != hdr+"\n"+strings.NewReplacer(" ", "\t", "/", "\t").Replace(strings.Join(expected, "\n")) {
		t.Fatal("incorrect table after local recovery", err)
	}
	path, _ := json.Marshal(r.Artifact.Path)
	for _, k := range []int{62, 133} {
		baseline := composeResult(a, t.Context(), calc+fmt.Sprintf("return record[%d];", k))
		search := composeResult(a, t.Context(), fmt.Sprintf("return tools.grep('^C%04d ',%s);", 159-k, path))
		if baseline.Error != "" || baseline.Output != expected[k] || len(baseline.Evidence.Children) != 4 || search.Error != "" || strings.TrimSpace(search.Output) != fmt.Sprintf("%d:%s", k+1, expected[k]) || len(search.Evidence.Children) != 1 || search.Evidence.Children[0].Tool != "grep" {
			t.Fatalf("follow-up: %q / %q", baseline.EffectiveOutput(), search.EffectiveOutput())
		}
	}
}

func TestComposeRecordHeader(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
	defer testutil.Cleanup(t, box.Close)
	installComposeTestRole(t, box, "", true, []string{"compose", "read", "grep"})
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read", "grep"})
	dir := t.TempDir()
	a.Executor().ExecutionState().OutputStore = core.NewOutputStore(dir)
	const header = "customer\trank\tdifference"
	run := func(code string, h any, save bool) core.ToolCallResult {
		args := map[string]any{"code": code, "save_result": save}
		if h != nil {
			args["record_header"] = h
		}
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "test", Name: "compose", Args: args}}, nil)
		return rs[0]
	}
	record := func(s string) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return "return {answer:'ok',record:" + string(b) + "}"
	}
	missing := record(header + "\nC0001\t1\t123\nC0002\t87")
	for _, tc := range []struct {
		code string
		h    any
		save bool
		msg  string
	}{
		{missing, header, true, "line 3"},
		{record(header + "\nC0002\t \t87"), header, true, "column 2"},
		{record(header + "\nC0002\t2\t87\textra"), header, true, "line 2"},
		{record("customer\tdifference\tunknown"), header, true, "line 1"},
		{record("customer\trank\trank"), header, true, "line 1"},
		{record("difference\tcustomer\trank\n-4\tBlue"), header, true, "line 2"},
		{record("difference\tcustomer\trank\n-4\tBlue\t "), header, true, "column 3"},
		{record(header), `customer\trank\tdifference`, true, "outer argument"},
		{record(`customer\trank\tdifference`), header, true, "line 1 contains literal"},
		{record(header + "\nC0002\t2\t87\n\n"), header, true, "line 3"},
		{`return "unstructured"`, header, true, "line 1"},
		{missing, "col\tcol", true, "distinct"},
		{missing, "col\t", true, "nonempty"},
		{missing, false, true, "header"},
		{missing, header, false, "save_result"},
	} {
		r := run(tc.code, tc.h, tc.save)
		if !strings.Contains(r.Error, tc.msg) || r.Artifact.Path != "" {
			t.Fatalf("want %s, got %q", tc.msg, r.Error)
		}
	}
	for _, tc := range []struct{ expr, want string }{
		{"{}", "array of row objects"},
		{"Array(1)", "row 1"},
		{"[{customer:'C',difference:10}]", "rank at row 1"},
		{"[Object.create({customer:'C',rank:1,difference:10})]", "customer at row 1"},
		{"[{customer:'C',rank:1,difference:Infinity}]", "difference at row 1"},
		{"[{customer:'C',rank:1,difference:null}]", "difference at row 1"},
		{"[{customer:'C',rank:1,difference:'a\\tb'}]", "difference at row 1"},
		{"[{customer:'C',rank:1,difference:'界'.repeat(87382)}]", "256 KiB"},
	} {
		result := run("return {answer:'ok',record:tools.tsv("+tc.expr+")}", header, true)
		if !strings.Contains(result.Error, tc.want) || result.Artifact.Path != "" {
			t.Fatalf("formatter %s: %s", tc.expr, result.Error)
		}
	}
	const credential = "record-tsv-sentinel\tprivate-cell"
	secrets.Register(credential)
	if r := run(record(header+"\n"+credential+"\t7"), header, true); !strings.Contains(r.Error, "line 2") {
		t.Fatalf("redaction collapsed two cells: %q", r.Error)
	}
	for _, source := range []string{
		"difference\tcustomer\trank\n" + credential + "\t7",
		"difference\tcustomer\trank\n7\t" + credential,
		"rank\tcustomer\tdifference\nprivate-cell\trecord-tsv-sentinel\t7",
	} {
		if r := run(record(source), header, true); !strings.Contains(r.Error, "line 2") || r.Artifact.Path != "" {
			t.Fatalf("reordered redaction accepted: %q", r.Error)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("failed checks created files: %v %v", files, err)
	}
	const isolated = `
		if (Object.getOwnPropertyNames(globalThis).some(k => k.startsWith("__compose")))
			throw Error("internal binding visible");
		globalThis.__composeHeader = "ignored";
		globalThis.__composeRemaining = () => -1;
		return tools.tsv([{customer:"A", rank:1, difference:tools.remainingCalls() > 0}])`
	const localRetry = `const rows=[{difference:false,rank:0,customer:'蓝'},{difference:-5,customer:'B'}];
try {tools.tsv(rows)} catch(e) {if (!String(e).includes("rank at row 2")) throw e; rows[1].rank=2}
return {answer:"ok",record:tools.tsv(rows)}`
	for _, tc := range []struct{ code, want string }{
		{isolated, header + "\nA\t1\ttrue"},
		{localRetry, header + "\n蓝\t0\tfalse\nB\t2\t-5"},
		{`return {answer:"none",record:tools.tsv([])}`, header},
	} {
		r := run(tc.code, header, true)
		if r.Error != "" || len(r.Evidence.Children) != 0 {
			t.Fatalf("formatting: %+v", r)
		}
		data, err := os.ReadFile(r.Artifact.Path)
		if err != nil || string(data) != tc.want {
			t.Fatalf("formatted table %q, %v", data, err)
		}
	}
	// A UTF-8 boundary error is catchable inside the same program.
	sizeCheck := run(`const cell="😀".repeat(65535)+"xx";
tools.tsv([{k:cell}]);
try {tools.tsv([{k:cell+"x"}]);throw Error("oversized table accepted")} catch(e){if (!String(e).includes("256 KiB")) throw e}
return {answer:"boundary ok",record:tools.tsv([])}`, "k", true)
	if sizeCheck.Error != "" || !strings.HasPrefix(sizeCheck.Output, "boundary ok") {
		t.Fatalf("UTF-8 size: %+v", sizeCheck)
	}
	if r := run("return typeof tools.tsv", nil, false); r.Error != "" || r.Output != "undefined" {
		t.Fatalf("formatter without header: %+v", r)
	}
	for _, table := range []string{header, header + "\r\n蓝\t0\t-4\r\n"} {
		r := run(record(table), header, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		got, err := os.ReadFile(r.Artifact.Path)
		if err != nil || string(got) != table {
			t.Fatal("stored table changed", err)
		}
	}
	for _, end := range []string{"", "\n", "\r\n"} {
		source := "difference\tcustomer\trank\r\n-4\t蓝\t0" + end
		r := run(record(source), header, true)
		if r.Error != "" {
			t.Fatal(r.Error)
		}
		got, err := os.ReadFile(r.Artifact.Path)
		if err != nil || string(got) != header+"\r\n蓝\t0\t-4"+end || !strings.Contains(r.Output, "1 data rows") {
			t.Fatalf("ordered cells: %q %v", got, err)
		}
	}
	if r := run(missing, nil, true); r.Error != "" || r.Artifact.Path == "" {
		t.Fatal("legacy free-text mode failed", r.Error)
	}
	// The header alone requests persistence. A short string without a header stays inline.
	checkHeaderOnly := func(code string) core.ToolCallResult {
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "tsv", Name: "compose", Args: map[string]any{"code": code, "record_header": header}}}, nil)
		return rs[0]
	}
	for _, tc := range []struct{ code, want, receipt string }{
		{`return tools.tsv([{customer:"A",rank:0,difference:false}])`, header + "\nA\t0\tfalse", "Saved TSV. Data rows: 1."},
		{`return tools.tsv([])`, header, "Saved TSV. Data rows: 0."},
		{`return "difference\tcustomer\trank\n-42\t蓝\t1"`, header + "\n蓝\t1\t-42", "Saved TSV. Data rows: 1."},
		{`return {answer:"1/-42",record:tools.tsv([{customer:"蓝",rank:1,difference:-42}])}`, header + "\n蓝\t1\t-42", "1/-42"},
	} {
		r := checkHeaderOnly(tc.code)
		if r.Error != "" || !strings.Contains(r.Output, tc.receipt) || !r.Artifact.SavedRecord || !strings.HasPrefix(r.TextOutput().Render(), "[Saved record: "+r.Artifact.Path+"]\n") {
			t.Fatalf("header save: %+v", r)
		}
		data, err := os.ReadFile(r.Artifact.Path)
		if err != nil || string(data) != tc.want {
			t.Fatalf("header artifact: %.200q %v", data, err)
		}
	}
	for _, code := range []string{`return "customer\trank\tdifference\nC0001\t1"`, `return 42`, `return "x".repeat(262145)`} {
		if r := checkHeaderOnly(code); r.Error == "" || r.Artifact.Path != "" {
			t.Fatalf("invalid standalone table persisted: %+v", r)
		}
	}
	secrets.Register("compose-record-credential-example-abc123")
	redacted := checkHeaderOnly(`return tools.tsv([{customer:"C",rank:0,difference:"compose-record-credential-example-abc123"}])`)
	if redacted.Error != "" {
		t.Fatal(redacted.Error)
	}
	data, err := os.ReadFile(redacted.Artifact.Path)
	if err != nil || string(data) != header+"\nC\t0\t"+secrets.Replacement {
		t.Fatalf("direct TSV redaction failed: %v", err)
	}
	conflict := run(`return tools.read("never-read")`, header, false)
	if conflict.Error == "" || conflict.Artifact.Path != "" || len(conflict.Evidence.Children) != 0 {
		t.Fatal("conflict must fail before executing user code")
	}
	installComposeTestRole(t, box, "", false, []string{"compose", "read"})
	if r := run(record(header), header, true); r.Error == "" || r.Artifact.Path != "" {
		t.Fatal("unexpected table in ordinary role")
	}
}

func TestComposeRecordLabel(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
	defer testutil.Cleanup(t, box.Close)
	names := []string{"compose", "read"}
	installComposeTestRole(t, box, "", true, names)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole(names)
	run := func(label any, save bool) core.ToolCallResult {
		args := map[string]any{"code": `return {answer:"ok",record:"hello"}`, "record_label": label, "save_result": save}
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "save", Name: "compose", Args: args}}, nil)
		return rs[0]
	}
	const secret = "sensitive-record-label-9832"
	secrets.Register(secret)
	if r := run("一期 "+secret, true); r.Error != "" || r.Artifact.RecordLabel != "一期 "+secrets.Replacement {
		t.Fatal(r)
	}
	for _, bad := range []any{false, "", "a\nb", strings.Repeat("蓝", 33)} {
		if r := run(bad, true); r.Error == "" || r.Artifact.Path != "" {
			t.Fatal(r)
		}
	}
	if r := run("batch", false); r.Error == "" || r.Artifact.Path != "" {
		t.Fatal(r)
	}
}
