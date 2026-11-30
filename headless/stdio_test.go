package headless

import "testing"

func TestParseArgs(t *testing.T) {
	for _, test := range []struct {
		name              string
		args              []string
		selected, invalid bool
		prompt, format    string
	}{
		{"tui", nil, false, false, "", "text"},
		{"acp", []string{"--acp"}, false, false, "", "text"},
		{"native", []string{"--headless"}, true, false, "", "stream-json"},
		{"obsolete shortcut", []string{"--stream-json"}, true, true, "", ""},
		{"obsolete flag", []string{"--headless", "--verbose"}, true, true, "", ""},
		{"prompt", []string{"-p", "hello", "--output-format", "stream-json"}, true, false, "hello", "text"},
		{"stream", []string{"-p", "--input-format=stream-json", "--output-format=stream-json", "--include-partial-messages"}, true, false, "", "stream-json"},
		{"unknown", []string{"--headless", "--unknown"}, true, true, "", ""},
		{"missing", []string{"--output-format"}, true, true, "", ""},
		{"format", []string{"--output-format", "text"}, true, true, "", ""},
		{"conflict", []string{"--headless", "-p", "hello"}, true, true, "", ""},
		{"conflicting input format", []string{"--headless", "--input-format=text"}, true, true, "", ""},
		{"matching input format", []string{"--input-format=stream-json", "--headless"}, true, false, "", "stream-json"},
		{"second print prompt", []string{"-p", "first", "--print=second"}, true, true, "", ""},
		{"second exec prompt", []string{"exec", "first", "--print", "second"}, true, true, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			o, selected, err := ParseArgs(test.args)
			if selected != test.selected || (err != nil) != test.invalid {
				t.Fatalf("selected=%v err=%v", selected, err)
			}
			if !test.invalid && (o.Prompt != test.prompt || o.InputFormat != test.format) {
				t.Fatal(o)
			}
		})
	}
}

func TestRoleCLI(t *testing.T) {
	for _, args := range [][]string{{"--role", "review.yaml"}, {"--role=review.yaml", "exec", "hello"}, {"exec", "--role", "review.yaml", "hello"}, {"--headless", "--role=review.yaml"}} {
		opt, _, err := ParseArgs(args)
		if err != nil || opt.RolePath != "review.yaml" {
			t.Fatalf("%v: %+v %v", args, opt, err)
		}
	}
	for _, args := range [][]string{{"--role"}, {"--role="}, {"--role", "a", "--role", "b"}, {"exec", "--role="}} {
		if _, _, err := ParseArgs(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
