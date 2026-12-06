package core

import (
	"context"
	"nekocode/bot/command"
	"nekocode/bot/config"
	"nekocode/util/i18n"
	"strings"
	"testing"
)

func TestRelayEffortMenuLabelsOriginReference(t *testing.T) {
	cfg := config.Config{Providers: []config.ProviderConfig{{Name: "relay", BaseURL: "https://copilot.tencent.com/v2/chat/completions", Protocol: "openai", Models: []config.ModelDefinition{{Model: "glm-5.3-flash"}}}}}
	b := &Bot{cfg: &cfg}
	p := command.NewParser()
	p.Register("effort", nil)
	b.registerCommandMenus(p)
	menu, ok := p.Menu(context.Background(), "/effort")
	if !ok || len(menu.Items) != 4 {
		t.Fatalf("relay menu still has no efforts: %+v", menu)
	}
	if menu.Items[1].Value != "/effort low" || menu.Items[3].Value != "/effort max" {
		t.Fatal(menu.Items)
	}
	for _, item := range menu.Items {
		if !strings.Contains(item.Description, "原厂参考") || !strings.Contains(item.Description, "当前服务未确认") {
			t.Fatalf("reference hidden: %+v", item)
		}
	}
	for _, tc := range []struct {
		language                  i18n.Language
		title, label, description string
	}{
		{i18n.Chinese, "推理强度", "低", "优先速度，减少推理 原厂参考（zhipuai/glm-5.3-flash），当前服务未确认"},
		{i18n.English, "Reasoning effort", "low", "Faster, lighter reasoning (based on zhipuai/glm-5.3-flash; unconfirmed by this provider)"},
	} {
		menu, ok := p.Menu(i18n.WithLanguage(t.Context(), tc.language), "/effort")
		if !ok || len(menu.Items) != 4 || menu.Title != tc.title || menu.Items[1].Label != tc.label || menu.Items[1].Description != tc.description {
			t.Errorf("%s effort menu: %+v", tc.language, menu)
		}
	}
}
