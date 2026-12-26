package taskpanel

import (
	"errors"
	"testing"

	"nekocode/internal/i18n"
)

func TestTaskPromptFailureFollowsDisplayLanguage(t *testing.T) {
	d := &taskDetail{}
	for _, tc := range []struct {
		failure *taskPromptFailure
		en, zh  string
	}{
		{&taskPromptFailure{cause: errors.New("disk error")}, "Could not read the full task prompt: disk error · r retry", "读取完整任务提示词失败：disk error · r 重试"},
		{&taskPromptFailure{start: 42}, "Full prompt for this attempt not found (starting record 42) · r retry", "未找到本轮完整任务提示词（起始记录 42） · r 重试"},
	} {
		d.promptErr = tc.failure
		for lang, want := range map[i18n.Language]string{i18n.English: tc.en, i18n.Chinese: tc.zh} {
			m := Model{language: lang}
			if got := m.taskDetailError(d); got != want {
				t.Errorf("%s: got %q, want %q", lang, got, want)
			}
		}
	}
}
