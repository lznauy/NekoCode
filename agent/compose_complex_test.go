package agent

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"nekocode/agent/policy"
	"nekocode/extension"
	"nekocode/extension/roles"
	skill "nekocode/extension/skills"
	"nekocode/internal/testutil"
	"nekocode/tools/catalog"
	"nekocode/tools/workspace"
)

type composeCase struct {
	files          map[string]string
	graphVisit     map[string]bool // Expected read footprint, including the disabled gate.
	question, want string
}

func complexComposeCase(t *testing.T, task string, seed int64) composeCase {
	t.Helper()
	r := rand.New(rand.NewSource(seed))
	c := composeCase{files: map[string]string{}}
	save := func(name string, value any) {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		c.files[name] = string(data)
	}
	name := func() string { return fmt.Sprintf("part-%08x.json", r.Uint32()) }
	switch task {
	case "join":
		// Two manifests share a shard. Duplicate IDs also occur within distinct shards.
		type record struct {
			ID     string
			Status string
			Units  int
		}
		shards := []string{name(), name(), name()}
		a, b, d := 1+r.Intn(19), 1+r.Intn(19), 1+r.Intn(19)
		for i, units := range []int{a, b, d} {
			rows := []record{{"common", "paid", 7}, {fmt.Sprintf("id-%d", i), "paid", units}}
			for j := 0; j < 18; j++ {
				rows = append(rows, record{fmt.Sprintf("skip-%08x", r.Uint32()), "void", 1 + r.Intn(99)})
			}
			r.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
			save(shards[i], rows)
		}
		left, right := name(), name()
		save("index.json", []string{left, right})
		save(left, shards[:2])
		save(right, shards[1:])
		save(name(), []record{{"unreferenced", "paid", 999}})
		c.question = "Starting from index.json, follow the manifest filenames, then their shard filenames. Across referenced shards, keep paid records (Status), count unique ID values and sum their Units once per ID. Copies agree. Return only count/sum as two decimal integers separated by /."
		c.want = fmt.Sprintf("4/%d", 7+a+b+d)
	case "fallback":
		type replica struct {
			Epoch int
			Ready bool
			Value string
		}
		var manifests, selected []string
		for i := 0; i < 3; i++ {
			epoch := 100 + r.Intn(900)
			slot := (int(seed%3) + i) % 3
			value := fmt.Sprintf("v%08x", r.Uint32())
			var paths []string
			for j := 0; j < 3; j++ {
				path := name()
				item := replica{epoch - 1, j%2 == 0, fmt.Sprintf("d%08x", r.Uint32())}
				if j >= slot {
					item = replica{epoch, true, value}
					if j > slot {
						item.Value = "later-copy"
					}
				}
				if j == slot-1 {
					item.Epoch = epoch
					item.Ready = false
				}
				save(path, item)
				paths = append(paths, path)
			}
			path := name()
			save(path, map[string]any{"epoch": epoch, "replicas": paths})
			manifests = append(manifests, path)
			selected = append(selected, value)
		}
		save("index.json", manifests)
		c.question = "Read index.json. For each listed manifest in order, inspect its replicas in listed order and choose the FIRST one with Ready true and Epoch equal to the manifest's epoch. Return only the three selected Value strings joined with | in manifest order."
		c.want = strings.Join(selected, "|")
	case "reconcile":
		type pair struct{ Before, After string }
		var pairs []pair
		count, delta := 0, 0
		for i := 0; i < 8; i++ {
			before, after := map[string]int{}, map[string]int{}
			for j := 0; j < 10; j++ {
				key := fmt.Sprintf("k%08x", r.Uint32())
				before[key] = 1 + r.Intn(50)
				after[key] = before[key]
				switch j {
				case 0:
					delete(after, key)
					count++
					delta -= before[key]
				case 1:
					change := 1 + r.Intn(10)
					after[key] += change
					count++
					delta += change
				}
			}
			after["new"] = 1 + r.Intn(50)
			count++
			delta += after["new"]
			p := pair{name(), name()}
			save(p.Before, before)
			save(p.After, after)
			pairs = append(pairs, p)
		}
		save("index.json", pairs)
		c.question = "index.json lists eight independent Before/After filename pairs in order. Each file maps keys to integer balances. Within each pair count keys whose value changed, including added and removed keys (absent means zero). Sum the signed After minus Before differences. Across all pairs return only changedCount/signedSum, using decimal integers."
		c.want = fmt.Sprintf("%d/%d", count, delta)
	case "graph":
		type node struct {
			Enabled bool
			Units   int
			Links   []string
		}
		paths := make([]string, 11)
		for i := range paths {
			paths[i] = name()
		}
		// 0..7 are reachable, 8 is a disabled gate, 9 and 10 sit behind it.
		edges := [][]int{{1, 2, 8}, {3, 4}, {4, 5}, {0, 6}, {6, 7}, {7, 2}, {4}, {1}, {9}, {10}, {}}
		c.graphVisit = map[string]bool{"index.json": true}
		sum := 0
		for i, children := range edges {
			n := node{Enabled: i != 8, Units: 1 + r.Intn(99), Links: []string{}}
			for _, j := range children {
				n.Links = append(n.Links, paths[j])
			}
			r.Shuffle(len(n.Links), func(i, j int) { n.Links[i], n.Links[j] = n.Links[j], n.Links[i] })
			save(paths[i], n)
			c.graphVisit[paths[i]] = i <= 8
			if i < 8 {
				sum += n.Units
			}
		}
		save("index.json", []string{paths[0], paths[1]})
		c.question = "index.json lists graph roots. Follow Links recursively from enabled nodes only. Count each reachable enabled file once by filename and sum its Units once. The graph contains cycles, shared descendants and a disabled gate. Return only count/sum as decimal integers."
		c.want = fmt.Sprintf("8/%d", sum)
	default:
		t.Fatal("unknown case", task)
	}
	return c
}

func writeComposeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestComposeReadJSON(t *testing.T) {
	root := writeComposeFiles(t, map[string]string{
		"nested.json":  "{\n\"text\": \"1:x #tag\",\n\"values\":[null,42]}",
		"partial.json": "null\n" + strings.Repeat("\n", 500),
		"bad.json":     "{broken",
		"scalar.json":  "false",
	})
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read"})
	for _, tc := range []struct{ code, want string }{
		{`const x=tools.readJSON("nested.json");return x.text+x.values[1]`, "1:x #tag42"},
		{`return String(tools.readJSON("scalar.json"))`, "false"},
	} {
		got := composeResult(a, t.Context(), tc.code)
		if got.Error != "" || got.Output != tc.want || len(got.Evidence.Children) != 1 || got.Evidence.Children[0].ReturnedHash == "" {
			t.Fatalf("%+v", got)
		}
	}
	for _, path := range []string{"bad.json", "partial.json", "missing.json"} {
		got := composeResult(a, t.Context(), fmt.Sprintf("return String(tools.readJSON(%q))", path))
		if got.Error == "" || len(got.Evidence.Children) != 1 {
			t.Fatalf("%s: %+v", path, got)
		}
	}
	a.Executor().RestrictToRole([]string{"compose"})
	got := composeResult(a, t.Context(), `return String(tools.readJSON("scalar.json"))`)
	if got.Error == "" || len(got.Evidence.Children) != 1 || got.Evidence.Children[0].NonExecution.Stage != "mode" {
		t.Fatalf("%+v", got)
	}
}

func TestComposeComplexLookups(t *testing.T) {
	for _, task := range []string{"join", "fallback"} {
		for seed := int64(19829); seed <= 19830; seed++ {
			t.Run(fmt.Sprintf("%s-%d", task, seed), func(t *testing.T) {
				c := complexComposeCase(t, task, seed)
				root := writeComposeFiles(t, c.files)
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
				defer testutil.Cleanup(t, box.Close)
				a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
				a.Executor().RestrictToRole([]string{"compose", "read"})
				code := `const read=tools.readJSON, shards=new Set(), paid=new Map();
					for (const manifest of read("index.json")) for(const shard of read(manifest)) shards.add(shard);
					for(const shard of shards) for(const row of read(shard)) if(row.Status==="paid") paid.set(row.ID,row.Units);
					return paid.size+"/"+[...paid.values()].reduce((a,b)=>a+b,0);`
				calls := 6
				if task == "fallback" {
					calls = 10
					code = `const read=tools.readJSON, result=[];
						for(const file of read("index.json")) {
							const m=read(file);
							for(const path of m.replicas) {
								const r=read(path);
								if(r.Ready && r.Epoch===m.epoch) { result.push(r.Value);break; }
							}
						}
						return result.join("|");`
				}
				got := composeResult(a, t.Context(), code)
				if got.Error != "" || got.Output != c.want || len(got.Evidence.Children) != calls {
					t.Fatalf("expected %q, got %+v", c.want, got)
				}
			})
		}
	}
}

func TestComposeGraphAndReconcile(t *testing.T) {
	for seed := int64(19829); seed <= 19830; seed++ {
		for _, task := range []string{"graph", "reconcile"} {
			t.Run(fmt.Sprintf("%s-%d", task, seed), func(t *testing.T) {
				fixture := complexComposeCase(t, task, seed)
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, fixture.files), nil)})
				defer testutil.Cleanup(t, box.Close)
				a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
				a.Executor().RestrictToRole([]string{"compose", "read"})
				if task == "graph" {
					got := composeResult(a, t.Context(), `const seen=new Set(), pending=tools.readJSON("index.json");
						let count=0, sum=0;
						while(pending.length) {
							const path=pending.pop();
							if(seen.has(path)) continue;
							seen.add(path);
							const node=tools.readJSON(path);
							if(!node.Enabled) continue;
							count++; sum+=node.Units; pending.push(...node.Links);
						}
						return count+"/"+sum;`)
					if got.Error != "" || got.Output != fixture.want || len(got.Evidence.Children) != 10 {
						t.Fatalf("%+v", got)
					}
					return
				}
				// The first program returns only outstanding pairs and partial totals.
				const chunk = `
					while(state.pairs.length && tools.remainingCalls()>=2) {
						const pair=state.pairs.shift();
						const before=tools.readJSON(pair.Before), after=tools.readJSON(pair.After);
						for(const key of new Set([...Object.keys(before),...Object.keys(after)])) {
							const delta=(after[key]??0)-(before[key]??0);
							if(delta!==0) { state.changed++; state.sum+=delta; }
						}
					}
					return state.pairs.length ? JSON.stringify(state) : state.changed+"/"+state.sum;`
				first := composeResult(a, t.Context(), `const state={pairs:tools.readJSON("index.json"),changed:0,sum:0};`+chunk)
				if first.Error != "" || !json.Valid([]byte(first.Output)) || len(first.Evidence.Children) != 11 {
					t.Fatalf("first chunk: %+v", first)
				}
				second := composeResult(a, t.Context(), "const state="+first.Output+";"+chunk)
				if second.Error != "" || second.Output != fixture.want || len(second.Evidence.Children) != 6 {
					t.Fatalf("second chunk: %+v", second)
				}
				seen := map[string]bool{}
				for _, child := range append(first.Evidence.Children, second.Evidence.Children...) {
					if len(child.Executions) != 1 {
						t.Fatalf("missing read receipt for %s", child.CallID)
					}
					args := child.Executions[0].ArgumentsHash
					if args == "" || seen[args] {
						t.Fatalf("missing or repeated read arguments for %s", child.CallID)
					}
					seen[args] = true
				}
			})
		}
	}
}

func TestComposeRemainingCalls(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, map[string]string{"a": "one"}), nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read"})
	got := composeResult(a, t.Context(), `const budget=tools.remainingCalls, counts=[budget()];
		try { tools.batch(Array(13).fill({tool:"read",args:{path:"a"}})); } catch(e) {}
		counts.push(budget());
		tools.batch([{tool:"read",args:{path:"a"}},{tool:"read",args:{path:"a"}}]);
		counts.push(budget());
		try { tools.read("a-missing-file"); } catch(e) {}
		counts.push(budget());
		while(budget()) tools.read("a");
		counts.push(budget());
		return counts.join("/");`)
	if got.Error != "" || got.Output != "12/12/10/9/0" || len(got.Evidence.Children) != 12 {
		t.Fatalf("%+v", got)
	}
}

// Use the same role manifest loader and binding used by foreground sessions.
func installComposeTestRole(t *testing.T, box *catalog.Toolbox, limit string, records bool, names []string, extra ...string) roles.Profile {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "bulk.role.yaml")
	refs := make([]string, len(names))
	for i, name := range names {
		refs[i] = "builtin/" + name
	}
	manifest := "schema_version: 2\nid: bulk\ninstructions: Inspect the supplied files.\ntools: [" + strings.Join(refs, ",") + "]\n"
	manifest += strings.Join(extra, "\n")
	if records {
		manifest += "compose_records: true\n"
	}
	if limit != "" {
		manifest += "compose_max_calls: " + limit + "\n"
	}
	if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := roles.LoadMain(dir, path, box.Registry.Has)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := extension.BindRole(t.Context(), profile, dir, nil, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(binding.Close)
	binding.Install(box.Registry, skill.NewWithDirs(nil, box.Registry, 64000, nil))
	return binding.Profile
}

// Match an isolated numeric answer, including common formatting mistakes.
// Conflicting candidate answers are ambiguous. Prose alone is unscored.
var composeNumericPair = regexp.MustCompile(`(?im)^[ \t]*(?:(?:count/sum|changedcount/signedsum)[ \t]*:[ \t]*)?([0-9]+)(?:[ \t]*/[ \t]*|[ \t]+|[ \t]*\n[ \t]*)(-?[0-9]+)[ \t]*$`)

func numericComposeAnswer(answer string) string {
	text := strings.NewReplacer("**", "", "`", "", "\r\n", "\n").Replace(answer)
	value := ""
	for _, pair := range composeNumericPair.FindAllStringSubmatch(text, -1) {
		candidate := pair[1] + "/" + pair[2]
		if value != "" && candidate != value {
			return ""
		}
		value = candidate
	}
	return value
}

func TestComposeNumericAnswer(t *testing.T) {
	for answer, want := range map[string]string{"**count/sum: 8 / 544**": "8/544", "**24/1**": "24/1", "8\n413": "8/413", "8 413": "8/413", "Result follows.\n24 / -4": "24/-4", "8/544\n11/704": "", "mentions 8/544 in prose": "", "11/704": "11/704"} {
		if got := numericComposeAnswer(answer); got != want {
			t.Errorf("%q: got %q want %q", answer, got, want)
		}
	}
}

func TestComposeRoleBudgetSwitch(t *testing.T) {
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, map[string]string{"a": "x"}), nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	for _, tc := range []struct {
		field string
		limit int
	}{{"24", 24}, {"", 12}, {"12", 12}, {"1", 1}, {"17", 17}, {"48", 48}} {
		p := installComposeTestRole(t, box, tc.field, false, []string{"compose", "read"})
		a.Executor().RestrictToRole(p.Tools)
		entry, err := box.Registry.Lookup("compose")
		if err != nil || !entry.ExplicitRoleOnly || !entry.StandardOnly || !strings.Contains(entry.Tool.Description(), fmt.Sprintf("%d calls per program", tc.limit)) {
			t.Fatalf("entry %+v, error %v", entry, err)
		}
		r := composeResult(a, t.Context(), `const start=tools.remainingCalls();
			while(tools.remainingCalls()) tools.read("a");
			try { tools.read("a"); } catch(e) { return start+"/"+String(e); } return "cap exceeded";`)
		if !strings.Contains(r.Output, fmt.Sprintf("%d/RangeError: %d-call budget: %d used", tc.limit, tc.limit, tc.limit)) || len(r.Evidence.Children) != tc.limit || r.Error != "" {
			t.Fatalf("%+v", r)
		}
	}
	p := installComposeTestRole(t, box, "24", false, []string{"read"})
	a.Executor().RestrictToRole(p.Tools)
	if err := a.Executor().CheckToolPolicy("compose"); err == nil {
		t.Fatal("budget granted compose access")
	}
}
