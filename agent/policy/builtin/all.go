package builtin

import (
	"context"
	"fmt"

	"nekocode/agent/policy"
)

// dashIfEmpty renders an empty string as "-" in audit trigger output, matching
// the registry's formatting convention for missing values.
func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func All() []policy.Hook {
	return []policy.Hook{
		ReadBeforeWriteHook(),
		GarbledCircuitBreaker(),
	}
}

// Register installs all built-in hooks into p.
func Register(p *policy.Policy) {
	for _, h := range All() {
		if err := p.Register(h); err != nil {
			panic(fmt.Errorf("invalid built-in hook %q: %w", h.Name, err))
		}
	}
}

const ReadBeforeWrite = "read_before_write"

// ReadBeforeWriteHook requires a successful dedicated read before modifying an
// existing file. It deliberately does not infer reads from shell command text
// or accept an edit anchor as equivalent evidence.
func ReadBeforeWriteHook() policy.Hook {
	return policy.Hook{Guard: true,
		BehaviorVersion: "1",
		Name:            ReadBeforeWrite, Point: policy.PreToolUse,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			tool := s.Facts().Tool
			name := tool.Name
			if name != "edit" && name != "write" {
				return nil, nil
			}
			path := tool.TargetPath
			if path == "" || !tool.TargetExists || tool.TargetWasRead {
				return nil, nil
			}
			return &policy.Result{Decision: &policy.Decision{Action: policy.Reject,
				ReasonCode: ReadBeforeWrite,
				Reason:     "你正在修改 " + path + "，但 ledger 中没有该文件的读取记录。请先 Read 确认当前内容，确认差异后再 edit/write。",
			}}, nil
		},
		DescribeTrigger: func(s policy.State) string {
			tool := s.Facts().Tool
			return fmt.Sprintf("target=%s exists=%t was_read=%t",
				dashIfEmpty(tool.TargetPath), tool.TargetExists, tool.TargetWasRead)
		},
	}
}

func GarbledCircuitBreaker() policy.Hook {
	return policy.Hook{Guard: true,
		BehaviorVersion: "1",
		Name:            "garbled_circuit_breaker", Point: policy.Stop,
		Run: func(_ context.Context, s policy.State) (*policy.Result, error) {
			if s.Facts().Response.GarbledCount >= 5 {
				return &policy.Result{Decision: &policy.Decision{Action: policy.Terminate, StopReason: policy.StopFormatError}}, nil
			}
			if s.Facts().Response.Intent == policy.FinalIntentFormatError {
				// A format error is normally the run's final state, so nothing
				// would ever ask the model to redo the call. Pointing it back at
				// the native tool schema is what actually prevents a repeat.
				return &policy.Result{Hints: []policy.Hint{{
					Type: "garbled_tool_call", Severity: "critical",
					Content: "你上一条回复没有形成可执行的调用，内容被当作纯文本丢弃了。调用工具必须使用提供的原生工具调用通道，参数按工具 schema 传递；不要用文本写出调用标记（如 DSML / invoke / parameter）或 JSON 文本。请重新发起这次调用。",
				}}}, nil
			}
			return nil, nil
		},
		DescribeTrigger: func(s policy.State) string {
			return fmt.Sprintf("garbled_count=%d intent=%s",
				s.Facts().Response.GarbledCount, dashIfEmpty(string(s.Facts().Response.Intent)))
		},
	}
}
