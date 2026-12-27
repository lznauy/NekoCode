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
		{"stdin prompt", []string{"-p", "-", "--output-format=json"}, true, false, "", "text"},
		{"missing resume", []string{"--resume", "-", "--headless"}, true, true, "", ""},
		{"flag with value", []string{"--include-partial-messages=true"}, true, true, "", ""},
		{"unknown before headless", []string{"--other", "--output-format=json"}, true, true, "", ""},
		{"prompt", []string{"-p", "hello", "--output-format", "stream-json"}, true, false, "hello", "text"},
		{"stream", []string{"-p", "--input-format=stream-json", "--output-format=stream-json", "--include-partial-messages"}, true, false, "", "stream-json"},
		{"resume without output mode", []string{"--resume", "saved"}, true, true, "", ""},
		{"partial without stream output", []string{"--include-partial-messages"}, true, true, "", ""},
		{"new without resume", []string{"--new-if-missing"}, true, true, "", ""},
		{"malformed separator", []string{"exec", "--=discarded", "hello"}, true, true, "", ""},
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

func TestAttachmentDirCLI(t *testing.T) {
	for _, args := range [][]string{
		{"--headless", "--attachment-dir", "/var/lib/attachments"},
		{"--headless", "--attachment-dir=/var/lib/attachments"},
		{"--headless", "--include-partial-messages", "--attachment-dir", "/var/lib/attachments"},
	} {
		opt, selected, err := ParseArgs(args)
		if !selected || err != nil || opt.AttachmentDir != "/var/lib/attachments" {
			t.Fatalf("%v: selected=%v opt=%+v err=%v", args, selected, opt, err)
		}
	}
	for _, args := range [][]string{
		{"--headless", "--attachment-dir"},
		{"--headless", "--attachment-dir="},
		{"--headless", "--attachment-dir", "/a", "--attachment-dir", "/b"},
	} {
		if _, _, err := ParseArgs(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
