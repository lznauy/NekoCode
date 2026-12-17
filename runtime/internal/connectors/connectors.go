package connectors

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
)

type Connector interface {
	Name() string
	Start(ctx context.Context) error
	Stop() error
	HandleCommand(ctx context.Context, args []string) (string, error)
}

type ConnectorStatusViewer interface {
	ConnectorStatusView() core.ConnectorView
}

type ConnectorCommandMenu interface {
	CommandMenu(ctx context.Context, args []string) (protocol.CommandMenu, bool)
}

type ConnectorFactory func(rt core.ConnectorRuntime) Connector

// Registration is also the source of truth for the /im command. Instances
// are constructed lazily, without holding the registry lock across host code.
type registration struct {
	once     sync.Once
	factory  ConnectorFactory
	instance Connector
}

type Manager struct {
	mu      sync.Mutex
	runtime core.ConnectorRuntime
	entries map[string]*registration // nil once closed
}

func NewManager(rt core.ConnectorRuntime) *Manager {
	return &Manager{runtime: rt, entries: make(map[string]*registration)}
}

func (m *Manager) Register(name string, factory ConnectorFactory) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || factory == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		return
	}
	if m.entries[name] == nil {
		m.entries[name] = &registration{}
	}
	m.entries[name].factory = factory
}

func (m *Manager) Available() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries) != 0
}

func (m *Manager) Handle(ctx context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return m.connectOverview(), nil
	}
	name := strings.ToLower(strings.TrimSpace(args[0]))
	if name == "" {
		return m.connectOverview(), nil
	}
	conn, err := m.connector(ctx, name)
	if err != nil {
		return "", err
	}
	return conn.HandleCommand(ctx, args[1:])
}

// connectOverview: 连接器状态与已连接设备概览 + 用法引导。
// /im connect 无参数时展示设备列表(替代已移除的 /devices)。
func (m *Manager) connectOverview() string {
	body := m.Devices()
	if strings.HasPrefix(body, "No connectors") {
		return body + "\nUsage: /im connect <connector>"
	}
	return body + "\n\nUsage: /im connect <connector>"
}

func (m *Manager) Disconnect(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return m.usageFor("im disconnect"), nil
	}
	conn, _ := m.instance(name)
	if conn == nil {
		return "", fmt.Errorf("connector %q is not initialized", name)
	}
	if err := conn.Stop(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s connector stopped.", name), nil
}

func (m *Manager) Devices() string {
	view := m.View()
	if len(view.Connectors) == 0 {
		return "No connectors registered."
	}
	var lines []string
	for _, conn := range view.Connectors {
		status := conn.Status
		if status == "" {
			status = "registered"
		}
		lines = append(lines, fmt.Sprintf("%s: %s", conn.Name, status))
		for _, device := range conn.Devices {
			label := device.Display
			if label == "" && device.Username != "" {
				label = "@" + device.Username
			}
			if label == "" {
				label = device.ID
			}
			lines = append(lines, "  - "+label)
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Manager) instance(name string) (Connector, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.entries[name]; entry != nil {
		return entry.instance, true
	}
	return nil, false
}

type namedConnector struct {
	name string
	conn Connector
}

// Copy names and instances together. Sorting and all host calls happen outside the lock.
func (m *Manager) snapshot() []namedConnector {
	m.mu.Lock()
	result := make([]namedConnector, 0, len(m.entries))
	for name, entry := range m.entries {
		result = append(result, namedConnector{name, entry.instance})
	}
	m.mu.Unlock()
	slices.SortFunc(result, func(a, b namedConnector) int { return strings.Compare(a.name, b.name) })
	return result
}

func (m *Manager) View() core.ConnectView {
	connectors := m.snapshot()
	views := make([]core.ConnectorView, len(connectors))
	for i, c := range connectors {
		view := core.ConnectorView{Status: "registered"}
		if viewer, ok := c.conn.(ConnectorStatusViewer); ok {
			view = viewer.ConnectorStatusView()
		}
		view.Name, view.Registered, view.Initialized = c.name, true, c.conn != nil
		views[i] = view
	}
	return core.ConnectView{Connectors: views}
}

func (m *Manager) connector(ctx context.Context, name string) (Connector, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	entry := m.entries[name]
	if entry == nil {
		names := slices.Sorted(maps.Keys(m.entries))
		m.mu.Unlock()
		return nil, fmt.Errorf("unknown connector %q. Available: %s", name, strings.Join(names, ", "))
	}
	if conn := entry.instance; conn != nil {
		m.mu.Unlock()
		return conn, nil
	}
	factory := entry.factory
	m.mu.Unlock()

	// HandleCommand configures credentials before a connector may Start.
	entry.once.Do(func() {
		conn := factory(m.runtime)
		m.mu.Lock()
		entry.instance = conn
		m.mu.Unlock()
	})
	conn, _ := m.instance(name)
	if conn == nil {
		return nil, fmt.Errorf("connector %q is unavailable", name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return conn, nil
}

func fileDeliverer(conn Connector) protocol.FileDeliverer {
	d, ok := conn.(protocol.FileDeliverer)
	if !ok {
		return nil
	}
	if viewer, ok := conn.(ConnectorStatusViewer); ok && !viewer.ConnectorStatusView().Running {
		return nil
	}
	return d
}

// DeliverFile sends a local file to the named connector's paired chats.
// The name * explicitly broadcasts to every running file-capable connector.
// It returns the connector names the file was sent through.
func (m *Manager) DeliverFile(ctx context.Context, name, path string) ([]string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return nil, errors.New("specify a delivery connector; * explicitly broadcasts")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var recipients []namedConnector
	if name == "*" {
		recipients = m.snapshot()
	} else {
		conn, registered := m.instance(name)
		if !registered {
			return nil, fmt.Errorf("unknown connector %q", name)
		}
		recipients = []namedConnector{{name, conn}}
	}
	var sent []string
	var errs []error
	for _, dest := range recipients {
		deliverer := fileDeliverer(dest.conn)
		if deliverer == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := deliverer.DeliverFile(ctx, path); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dest.name, err))
			continue
		}
		sent = append(sent, dest.name)
	}
	if len(sent) == 0 && len(errs) == 0 {
		if name != "*" {
			return nil, fmt.Errorf("connector %q is not running or does not support file delivery", name)
		}
		return nil, errors.New("no running connector supports file delivery (telegram and feishu do when configured)")
	}
	return sent, errors.Join(errs...)
}

func (m *Manager) usageFor(command string) string {
	m.mu.Lock()
	names := slices.Sorted(maps.Keys(m.entries))
	m.mu.Unlock()
	if len(names) == 0 {
		return "No connectors registered."
	}
	return "Usage: /" + command + " <connector>\nAvailable: " + strings.Join(names, ", ")
}

func (m *Manager) Close() error {
	m.mu.Lock()
	entries := m.entries
	m.entries = nil
	m.mu.Unlock()

	var errs []error
	for _, entry := range entries {
		// Drain an in-flight factory without initializing unused connectors.
		entry.once.Do(func() {})
		if entry.instance != nil {
			if err := entry.instance.Stop(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("failed to stop connectors: %w", errors.Join(errs...))
	}
	return nil
}
