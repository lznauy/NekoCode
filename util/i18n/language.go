// Package i18n provides display text for user interfaces.
package i18n

import "context"

type Language string

const (
	Chinese Language = "zh"
	English Language = "en"
)

// Text selects a UI-owned string before formatting or terminal-width truncation.
func (l Language) Text(zh, en string) string {
	if l == Chinese {
		return zh
	}
	return en
}

type languageKey struct{}

// WithLanguage scopes the display language to one request.
func WithLanguage(ctx context.Context, language Language) context.Context {
	return context.WithValue(ctx, languageKey{}, language)
}

// FromContext preserves the caller's default when a client has no preference.
func FromContext(ctx context.Context, fallback Language) Language {
	if language, ok := ctx.Value(languageKey{}).(Language); ok {
		return language
	}
	return fallback
}

// Option translates built-in setting values while retaining custom labels.
func (l Language) Option(value string) string {
	switch value {
	case "Standard":
		return l.Text("标准", value)
	case "Plan":
		return l.Text("规划", value)
	case "Super":
		return l.Text("协调", value)
	case "Auto", "auto":
		return l.Text("自动", value)
	case "Manual", "manual":
		return l.Text("手动", value)
	case "FULL":
		return l.Text("完全", value)
	case "minimal":
		return l.Text("最低", value)
	case "low":
		return l.Text("低", value)
	case "medium":
		return l.Text("中", value)
	case "high":
		return l.Text("高", value)
	case "xhigh":
		return l.Text("极高", value)
	case "max":
		return l.Text("最高", value)
	case "Off", "none":
		return l.Text("关闭", value)
	default:
		return value
	}
}
