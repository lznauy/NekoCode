package connectors

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/runtime/internal/core"
)

type statusConnector struct {
	name    string
	stopped bool
}

func TestConnectorConstructionDoesNotLockStatus(t *testing.T) {
	m := NewManager(nil)
	started, release := make(chan struct{}), make(chan struct{})
	var created atomic.Int32
	c := &statusConnector{name: "demo"}
	m.Register(c.name, func(core.ConnectorRuntime) Connector {
		if created.Add(1) == 1 {
			close(started)
			<-release
		}
		return c
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if conn, err := m.connector(t.Context(), c.name); conn != c || err != nil {
				t.Errorf("connector = %v, %v", conn, err)
			}
		})
	}
	<-started
	pending := make(chan core.ConnectView, 1)
	go func() { pending <- m.View() }()
	select {
	case v := <-pending:
		if len(v.Connectors) != 1 || v.Connectors[0].Initialized {
			t.Errorf("view during construction = %+v", v)
		}
	case <-time.After(time.Second):
		t.Error("status blocked by the connector factory")
	}
	close(release)
	wg.Wait()
	if err := m.Close(); err != nil || created.Load() != 1 || !c.stopped {
		t.Fatalf("created %d, stopped=%t, close=%v", created.Load(), c.stopped, err)
	}
}

func TestShutdownDrainsOnlyStartedFactories(t *testing.T) {
	m := NewManager(nil)
	started := make(chan struct{})
	c := &statusConnector{name: "active"}
	m.Register("active", func(core.ConnectorRuntime) Connector {
		close(started)
		timeout := time.After(2 * time.Second)
		for m.Available() {
			select {
			case <-timeout:
				t.Error("manager did not close registration during construction")
				return c
			default:
				runtime.Gosched()
			}
		}
		return c
	})
	m.Register("unused", func(core.ConnectorRuntime) Connector {
		t.Error("shutdown constructed unused connector")
		return nil
	})
	result := make(chan error, 1)
	go func() { _, err := m.connector(t.Context(), "active"); result <- err }()
	<-started
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || !c.stopped {
		t.Fatalf("pending lookup=%v stopped=%t", err, c.stopped)
	}
	m.Register("late", func(core.ConnectorRuntime) Connector { return c })
	if m.Available() || len(m.View().Connectors) != 0 {
		t.Fatal("closed manager accepted late registration")
	}
}

type countedFileConnector struct {
	fileConnector
	views int
}

func (c *countedFileConnector) ConnectorStatusView() core.ConnectorView {
	c.views++
	return core.ConnectorView{Running: true}
}

func TestNamedDeliveryReadsOnlyTheRecipient(t *testing.T) {
	m := NewManager(nil)
	a, b := &countedFileConnector{}, &countedFileConnector{}
	for name, c := range map[string]*countedFileConnector{"a": a, "b": b} {
		m.Register(name, func(core.ConnectorRuntime) Connector { return c })
		if _, err := m.Handle(t.Context(), []string{name}); err != nil {
			t.Fatal(err)
		}
	}
	sent, err := m.DeliverFile(t.Context(), "A", "receipt")
	if err != nil || len(sent) != 1 || sent[0] != "a" || a.views != 1 || b.views != 0 || len(b.delivered) > 0 {
		t.Fatalf("targeted delivery sent=%v err=%v status calls=%d,%d", sent, err, a.views, b.views)
	}
}

func (c statusConnector) Name() string { return c.name }
func (c statusConnector) Start(context.Context) error {
	return nil
}
func (c *statusConnector) Stop() error {
	c.stopped = true
	return nil
}
func (c statusConnector) HandleCommand(context.Context, []string) (string, error) {
	return "ok", nil
}
func (c *statusConnector) ConnectorStatusView() core.ConnectorView {
	return core.ConnectorView{
		Name:        c.name,
		Configured:  true,
		Running:     true,
		Status:      "running",
		Initialized: true,
	}
}

func TestConnectorManagerStartsConnector(t *testing.T) {
	manager := NewManager(nil)
	manager.Register("telegram", func(core.ConnectorRuntime) Connector {
		return &statusConnector{
			name: "telegram",
		}
	})

	if _, err := manager.Handle(context.Background(), []string{"telegram", "status"}); err != nil {
		t.Fatalf("handle: %v", err)
	}
	view := manager.View()
	var telegram core.ConnectorView
	for _, conn := range view.Connectors {
		if conn.Name == "telegram" {
			telegram = conn
		}
	}
	if !telegram.Initialized {
		t.Fatalf("connector was not initialized: %#v", telegram)
	}
}

func TestConnectorManagerDoesNotAutoStart(t *testing.T) {
	manager := NewManager(nil)
	startCalled := false
	manager.Register("failing", func(core.ConnectorRuntime) Connector {
		return &trackingConnector{name: "failing", started: &startCalled}
	})

	// Lazy init must dispatch the command WITHOUT calling Start: credentials
	// are configured via HandleCommand, so auto-starting would deadlock
	// first-time setup.
	if _, err := manager.Handle(context.Background(), []string{"failing"}); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if startCalled {
		t.Fatal("manager auto-started the connector on lazy init")
	}

	view := manager.View()
	for _, conn := range view.Connectors {
		if conn.Name == "failing" && !conn.Initialized {
			t.Fatal("connector should be initialized after first command")
		}
	}
}

type trackingConnector struct {
	name    string
	started *bool
}

func (c trackingConnector) Name() string { return c.name }
func (c trackingConnector) Start(context.Context) error {
	*c.started = true
	return fmt.Errorf("start failed")
}
func (c trackingConnector) Stop() error { return nil }
func (c trackingConnector) HandleCommand(context.Context, []string) (string, error) {
	return "", nil
}

func TestConnectorManagerView(t *testing.T) {
	manager := NewManager(nil)
	manager.Register("telegram", func(core.ConnectorRuntime) Connector {
		return &statusConnector{name: "telegram"}
	})
	manager.Register("slack", func(core.ConnectorRuntime) Connector {
		return &statusConnector{name: "slack"}
	})

	view := manager.View()
	if len(view.Connectors) != 2 {
		t.Fatalf("connectors = %d, want 2", len(view.Connectors))
	}
	if view.Connectors[0].Name != "slack" || view.Connectors[0].Initialized {
		t.Fatalf("first connector before init = %#v", view.Connectors[0])
	}
	if _, err := manager.Handle(context.Background(), []string{"telegram", "status"}); err != nil {
		t.Fatalf("handle: %v", err)
	}
	view = manager.View()
	var telegram core.ConnectorView
	for _, conn := range view.Connectors {
		if conn.Name == "telegram" {
			telegram = conn
		}
	}
	if !telegram.Initialized || !telegram.Running || !telegram.Configured || telegram.Status != "running" {
		t.Fatalf("telegram view = %#v", telegram)
	}
	devices := manager.Devices()
	if devices == "" || !strings.Contains(devices, "telegram") {
		t.Fatalf("devices = %q", devices)
	}
	if msg, err := manager.Disconnect("telegram"); err != nil || !strings.Contains(msg, "stopped") {
		t.Fatalf("Disconnect = %q err=%v", msg, err)
	}
}

// fileConnector is a running connector that records DeliverFile calls.
type fileConnector struct {
	statusConnector
	delivered []string
	fail      bool
}

func (c *fileConnector) DeliverFile(_ context.Context, path string) error {
	if c.fail {
		return fmt.Errorf("boom")
	}
	c.delivered = append(c.delivered, path)
	return nil
}

// stoppedFileConnector reports not-running and supports files.
type stoppedFileConnector struct {
	fileConnector
}

func (c *stoppedFileConnector) ConnectorStatusView() core.ConnectorView {
	return core.ConnectorView{Name: c.name, Status: "stopped"}
}

func TestDeliverFileRoutesByConnectorName(t *testing.T) {
	manager := NewManager(nil)
	tg := &fileConnector{}
	tg.name = "telegram"
	feishuConn := &fileConnector{}
	feishuConn.name = "feishu"
	plain := &statusConnector{name: "qqbot"}
	manager.Register("telegram", func(core.ConnectorRuntime) Connector { return tg })
	manager.Register("feishu", func(core.ConnectorRuntime) Connector { return feishuConn })
	manager.Register("qqbot", func(core.ConnectorRuntime) Connector { return plain })
	// Initialize every connector instance.
	for _, name := range []string{"telegram", "feishu", "qqbot"} {
		if _, err := manager.connector(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}

	// Named delivery hits one connector only.
	sent, err := manager.DeliverFile(context.Background(), "telegram", "/ws/a.zip")
	if err != nil || len(sent) != 1 || sent[0] != "telegram" {
		t.Fatalf("DeliverFile(telegram) = %v err=%v", sent, err)
	}
	if len(tg.delivered) != 1 || len(feishuConn.delivered) != 0 {
		t.Fatalf("delivered: tg=%v feishu=%v", tg.delivered, feishuConn.delivered)
	}

	// Explicit * delivers to every file-capable running connector.
	sent, err = manager.DeliverFile(context.Background(), "*", "/ws/b.zip")
	if err != nil || len(sent) != 2 {
		t.Fatalf("DeliverFile(all) = %v err=%v", sent, err)
	}

	// Unsupported or unknown connector names report clearly.
	if _, err := manager.DeliverFile(context.Background(), "qqbot", "/ws/c.zip"); err == nil {
		t.Fatal("qqbot has no file support, want error")
	}
	if _, err := manager.DeliverFile(context.Background(), "slack", "/ws/c.zip"); err == nil || !strings.Contains(err.Error(), "unknown connector") {
		t.Fatalf("unknown connector err = %v", err)
	}

	// Not-running connectors are skipped by the broadcast path.
	stopped := &stoppedFileConnector{}
	stopped.name = "wecom"
	manager.Register("wecom", func(core.ConnectorRuntime) Connector { return stopped })
	if _, err := manager.connector(context.Background(), "wecom"); err != nil {
		t.Fatal(err)
	}
	sent, err = manager.DeliverFile(context.Background(), "*", "/ws/d.zip")
	if err != nil {
		t.Fatalf("broadcast err = %v", err)
	}
	if len(sent) != 2 {
		t.Fatalf("broadcast = %v, want 2 (stopped wecom excluded)", sent)
	}
	if strings.Contains(strings.Join(sent, ","), "wecom") {
		t.Fatalf("stopped connector must be excluded: %v", sent)
	}

	if _, err := manager.DeliverFile(context.Background(), "", "/ws/report.zip"); err == nil {
		t.Fatal("empty target broadcast implicitly")
	}
	// When a named target fails, its error surfaces.
	feishuConn.fail = true
	if _, err := manager.DeliverFile(context.Background(), "feishu", "/ws/e.zip"); err == nil {
		t.Fatal("failing connector should surface the error")
	}
}

func TestBroadcastPreservesPartialFailure(t *testing.T) {
	manager := NewManager(nil)
	tg := &fileConnector{}
	tg.name = "telegram"
	fs := &fileConnector{fail: true}
	fs.name = "feishu"
	manager.Register("telegram", func(core.ConnectorRuntime) Connector { return tg })
	manager.Register("feishu", func(core.ConnectorRuntime) Connector { return fs })
	for _, name := range []string{"telegram", "feishu"} {
		if _, err := manager.connector(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	sent, err := manager.DeliverFile(context.Background(), "*", "/ws/report.zip")
	if len(sent) != 1 || sent[0] != "telegram" || err == nil || !strings.Contains(err.Error(), "feishu") {
		t.Fatalf("partial failure lost: sent=%v err=%v", sent, err)
	}
}
