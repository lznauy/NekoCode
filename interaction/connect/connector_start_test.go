package connect_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"nekocode/interaction/connect"
	"nekocode/interaction/connect/feishu"
	"nekocode/interaction/connect/qqbot"
	"nekocode/interaction/connect/telegram"
	"nekocode/interaction/connect/wecom"
	rt "nekocode/runtime"
)

type offlineRuntime struct {
	rt.ConnectorRuntime
	err      error
	attempts atomic.Int32
	entered  chan struct{}
	release  chan struct{}
}

func (r *offlineRuntime) Events(context.Context, rt.EventFilter) (<-chan rt.Event, error) {
	r.attempts.Add(1)
	r.entered <- struct{}{}
	<-r.release
	return nil, r.err
}

func (*offlineRuntime) ReportConnectorStatus(rt.ConnectorStatusPayload) {}

func TestConnectorsRequireOutboundEventsBeforeStarting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	offline := errors.New("event subscription unavailable")
	runtime := &offlineRuntime{err: offline, entered: make(chan struct{}), release: make(chan struct{})}
	for _, tc := range []struct {
		name string
		cfg  any
		conn interface {
			Start(context.Context) error
			ConnectorStatusView() rt.ConnectorView
		}
	}{
		{"telegram", telegram.Config{Profiles: []telegram.BotProfile{{Name: "demo", BotToken: "demo"}}}, telegram.New(runtime)},
		{"feishu", feishu.Config{AppID: "demo", AppSecret: "demo"}, feishu.New(runtime)},
		{"qqbot", qqbot.Config{AppID: "demo", AppSecret: "demo"}, qqbot.New(runtime)},
		{"wecom", wecom.Config{BotID: "demo", Secret: "demo"}, wecom.New(runtime)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := connect.DefaultFileStore().SaveVersioned(tc.name, tc.cfg, nil); err != nil {
				t.Fatal(err)
			}
			before := runtime.attempts.Load()
			for range 2 {
				result := make(chan error, 1)
				go func() { result <- tc.conn.Start(t.Context()) }()
				<-runtime.entered
				if view := tc.conn.ConnectorStatusView(); view.Running {
					t.Errorf("connector reports running while its event subscription is pending: %+v", view)
				}
				runtime.release <- struct{}{}
				if err := <-result; !errors.Is(err, offline) {
					t.Fatalf("start on disconnected runtime returned %v", err)
				}
			}
			if calls := runtime.attempts.Load() - before; calls != 2 {
				t.Fatalf("two starts made %d subscription attempts", calls)
			}
		})
	}
}
