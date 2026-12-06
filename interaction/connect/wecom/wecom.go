package wecom

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"nekocode/interaction/connect"
	controlruntime "nekocode/runtime"
)

// Connector bridges a WeCom intelligent robot WebSocket to the control
// runtime. The platform visibility rules are supplemented by an explicit
// NekoCode owner pairing because this channel can authorize local actions.
type Connector struct {
	rt      controlruntime.ConnectorRuntime
	base    *connect.Base
	startMu sync.Mutex

	questions *connect.QuestionTracker
	menus     *connect.CommandMenus

	routeMu sync.Mutex
	routes  map[controlruntime.RunID]string

	pendingMu sync.Mutex
	pending   []outboundMessage
	flushMu   sync.Mutex

	seenMu sync.Mutex
	seen   map[string]time.Time
}

func New(rt controlruntime.ConnectorRuntime) *Connector {
	return &Connector{
		rt:        rt,
		base:      connect.NewBase(rt, "wecom", "WeCom"),
		questions: connect.NewQuestionTracker(),
		menus:     connect.NewCommandMenus(),
		seen:      make(map[string]time.Time),
		routes:    make(map[controlruntime.RunID]string),
	}
}

func (c *Connector) Name() string { return "wecom" }

func (c *Connector) Start(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if !cfg.configured() {
		return errors.New("wecom bot credentials are not configured")
	}
	if c.base.IsRunning() {
		return nil
	}
	client := newWSClient(cfg.BotID, cfg.Secret)
	runCtx, generation, err := c.base.StartDispatch(ctx, eventSink{c: c, sender: client})
	if err != nil {
		return err
	}
	c.base.PublishStatus("connecting", "WeCom connector is authenticating.")
	go c.wsLoop(runCtx, client, generation)
	return nil
}

func (c *Connector) Stop() error { return c.base.Stop() }

func (c *Connector) ConnectorStatusView() controlruntime.ConnectorView {
	cfg, err := loadConfig()
	view := connect.StatusView("wecom", c.base.IsRunning())
	if err != nil {
		view.Status = "error"
		view.Message = err.Error()
		return view
	}
	view.Configured = cfg.configured()
	if cfg.BotID != "" {
		view.Metadata["bot_id"] = cfg.BotID
	}
	if cfg.Owner != nil {
		view.Devices = []controlruntime.ConnectorDeviceView{{
			ID:       cfg.Owner.UserID,
			Display:  cfg.Owner.UserID,
			LastSeen: cfg.Owner.LastSeen,
			PairedAt: cfg.Owner.PairedAt,
		}}
	}
	if !view.Configured {
		view.Status = "unconfigured"
		view.Message = "Run /im connect wecom add <bot-id> <secret> first."
	}
	return view
}

func (c *Connector) wsLoop(ctx context.Context, client *wsClient, generation int) {
	defer c.base.MarkStopped(generation)
	backoff := time.Second
	for {
		err := client.serve(ctx, func() {
			backoff = time.Second
			c.base.PublishStatus("running", "WeCom intelligent robot connected.")
			go c.flushPending(ctx, client)
		}, func(messageCtx context.Context, frame wsFrame, msg callbackMessage) {
			c.handleMessage(messageCtx, client, frame, msg)
		})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errSuperseded) {
			c.base.PublishStatus("error", "WeCom disconnected this client because another connection used the same bot.")
			return
		}
		c.base.PublishStatus("error", fmt.Sprintf("WeCom websocket disconnected: %v", err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (c *Connector) handleMessage(ctx context.Context, sender messageSender, frame wsFrame, msg callbackMessage) {
	dedupKey := msg.MessageID
	if dedupKey != "" {
		dedupKey = msg.BotID + "\x00" + dedupKey
	}
	if !c.acceptMessage(dedupKey, time.Now()) {
		_ = sender.replyText(ctx, frame.Headers.RequestID, "消息已收到，请勿重复发送。")
		return
	}
	text := strings.TrimSpace(msg.Text.Content)
	if msg.MessageType == "voice" {
		text = strings.TrimSpace(msg.Voice.Content)
	}
	if msg.MessageType != "text" && msg.MessageType != "voice" && msg.MessageType != "image" {
		_ = sender.replyText(ctx, frame.Headers.RequestID, "暂不支持这种消息类型，请发送文本或图片消息。")
		return
	}
	if msg.MessageType != "image" && (text == "" || msg.From.UserID == "" || msg.chatTarget() == "") {
		return
	}
	if msg.MessageType == "image" && (msg.From.UserID == "" || msg.chatTarget() == "") {
		return
	}

	cfg, paired, err := prepareMessage(msg.From.UserID, msg.chatTarget(), text)
	if err != nil {
		return
	}
	if paired {
		_ = sender.replyText(ctx, frame.Headers.RequestID, "NekoCode 已连接。现在可以发送任务或命令。")
		c.base.PublishStatus("paired", "WeCom connected: "+msg.From.UserID)
		return
	}
	if !cfg.isAllowed(msg.From.UserID) {
		_ = sender.replyText(ctx, frame.Headers.RequestID, "此企业微信账号尚未连接 NekoCode。请先在 NekoCode 中运行 /im connect wecom pair。")
		return
	}

	menuResult := c.menus.HandleText(ctx, c.rt, menuScope(msg), text)
	if menuResult.Handled {
		c.handleMenuResult(ctx, sender, frame.Headers.RequestID, msg, menuResult)
		return
	}
	commands := connect.CommandHandler{RT: c.rt, Questions: c.questions}
	if reply, handled := commands.Handle(ctx, text); handled {
		_ = sender.replyText(ctx, frame.Headers.RequestID, reply)
		return
	}
	out, start, err := menuResult.PrepareInput(ctx, c.rt, text)
	if err != nil {
		_ = sender.replyText(ctx, frame.Headers.RequestID, "错误: "+err.Error())
		return
	}
	if start == nil {
		if strings.TrimSpace(out) != "" {
			_ = sender.replyText(ctx, frame.Headers.RequestID, out)
		}
		return
	}
	// Image messages: download after the pairing gate, then reference the
	// file through the shared [Image #N] marker convention.
	var images []controlruntime.ImageAttachment
	if msg.MessageType == "image" {
		path, err := connect.DownloadImageToTemp(ctx, msg.Image.URL, "nekocode-wecom-*.jpg")
		if err != nil {
			_ = sender.replyText(ctx, frame.Headers.RequestID, "图片下载失败，请重发。")
			return
		}
		marker := fmt.Sprintf("[Image #%s]", msg.MessageID)
		text, images = connect.AppendDownloadedImage(text, images, marker, path)
	}
	input := controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "wecom", ID: msg.chatTarget()},
		Sender: controlruntime.SenderRef{ID: msg.From.UserID},
		Text:   text,
		Images: images,
	}
	err = c.routeRun(context.WithoutCancel(ctx), msg.chatTarget(), func() (controlruntime.RunID, error) { return start(input) })
	if err != nil {
		connect.ReleaseImages(images)
		_ = sender.replyText(ctx, frame.Headers.RequestID, "错误: "+err.Error())
		return
	}
	_ = sender.replyText(ctx, frame.Headers.RequestID, "任务已接收，完成后会发送结果。")
}

func menuScope(msg callbackMessage) string {
	return msg.From.UserID + "\x00" + msg.chatTarget()
}

const (
	seenMessageTTL  = 10 * time.Minute
	maxSeenMessages = 1024
)

// acceptMessage suppresses callback redelivery. WeCom documents msgid as the
// event deduplication key; without this guard a reconnect can execute the same
// local task twice.
func (c *Connector) acceptMessage(messageID string, now time.Time) bool {
	if messageID == "" {
		return true
	}
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	cutoff := now.Add(-seenMessageTTL)
	for id, seenAt := range c.seen {
		if seenAt.Before(cutoff) {
			delete(c.seen, id)
		}
	}
	if _, exists := c.seen[messageID]; exists {
		return false
	}
	if len(c.seen) >= maxSeenMessages {
		var oldestID string
		var oldest time.Time
		for id, seenAt := range c.seen {
			if oldestID == "" || seenAt.Before(oldest) {
				oldestID, oldest = id, seenAt
			}
		}
		delete(c.seen, oldestID)
	}
	c.seen[messageID] = now
	return true
}

func (c *Connector) handleMenuResult(ctx context.Context, sender messageSender, reqID string, msg callbackMessage, result connect.MenuResult) {
	switch {
	case result.Prompt != nil:
		_ = sender.replyText(ctx, reqID, connect.FormatMenu(result.Prompt))
	case result.Message != "":
		_ = sender.replyText(ctx, reqID, result.Message)
	case result.Command != "":
		out, start, err := result.PrepareCommand(ctx, c.rt, controlruntime.Input{
			Source: controlruntime.SourceRef{Kind: "wecom", ID: msg.chatTarget()},
			Sender: controlruntime.SenderRef{ID: msg.From.UserID},
		})
		if err == nil {
			if start == nil {
				_ = sender.replyText(ctx, reqID, out)
				return
			}
			err = c.routeRun(context.WithoutCancel(ctx), msg.chatTarget(), start)
		}
		if err != nil {
			_ = sender.replyText(ctx, reqID, "错误: "+err.Error())
			return
		}
	}
}

// routeRun makes starting a run and publishing its conversation route
// atomic with respect to the event sink. A fast runner can finish immediately;
// holding routeMu makes its delivery wait until StartRun returns the run ID.
func (c *Connector) routeRun(ctx context.Context, chatID string, start func() (controlruntime.RunID, error)) error {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	runID, err := start()
	if err != nil {
		return err
	}
	c.routes[runID] = chatID
	// Queued work cancelled before it starts has no terminal event or run
	// snapshot. Release just those routes when admission settles.
	if strings.HasPrefix(string(runID), "queued_") {
		if runs, ok := c.rt.(interface {
			WaitRun(context.Context, controlruntime.RunID) error
			LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool)
		}); ok {
			go func() {
				if runs.WaitRun(ctx, runID) == nil {
					if _, started := runs.LookupRun(runID); !started {
						c.clearRoute(runID)
					}
				}
			}()
		}
	}
	return nil
}

func (c *Connector) routeFor(runID controlruntime.RunID, owner *connect.Owner[string]) string {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	if chatID, ok := c.routes[runID]; ok {
		return chatID
	}
	// Direct-message owners are private and retain the existing connector
	// behavior of receiving events from other NekoCode surfaces. A group is
	// only targeted by a run explicitly started in that group.
	if owner != nil && owner.ChatID == owner.UserID {
		return owner.ChatID
	}
	return ""
}

func (c *Connector) clearRoute(runID controlruntime.RunID) {
	c.routeMu.Lock()
	delete(c.routes, runID)
	c.routeMu.Unlock()
}

// clearDeliveryState is required when the authorization identity changes.
// Queued messages already carry a concrete chat ID and must never survive an
// unpair/reset or bot replacement.
func (c *Connector) clearDeliveryState() {
	c.routeMu.Lock()
	clear(c.routes)
	c.routeMu.Unlock()
	c.pendingMu.Lock()
	c.pending = nil
	c.pendingMu.Unlock()
	c.seenMu.Lock()
	clear(c.seen)
	c.seenMu.Unlock()
	c.questions.Clear()
	c.menus.Clear()
}

type eventSink struct {
	c      *Connector
	sender messageSender
}

type outboundMessage struct {
	chatID  string
	binding deliveryBinding
	// Only prepared parts enter the retry queue; format errors are permanent.
	parts []string
}

func (out *outboundMessage) send(ctx context.Context, sender messageSender) error {
	for len(out.parts) > 0 {
		current, err := out.binding.current()
		if err != nil {
			return err
		}
		if !current {
			return nil
		}
		if err := sender.sendMarkdownPart(ctx, out.chatID, out.parts[0]); err != nil {
			return err
		}
		out.parts = out.parts[1:]
	}
	return nil
}

// Commands may finish with an empty result after sending their system reply.
func (s eventSink) Track(ev controlruntime.Event) {
	if ev.Type == controlruntime.EventRunDone {
		if p, ok := ev.Payload.(controlruntime.RunResult); ok && strings.TrimSpace(p.Output) == "" && p.Error == "" {
			s.c.clearRoute(ev.RunID)
		}
	}
}

func (eventSink) Caps() connect.Capabilities { return connect.Capabilities{} }

func (s eventSink) Post(ctx context.Context, intent connect.Intent) error {
	switch intent.Kind {
	case connect.IntentQuestion:
		if intent.Question != nil {
			s.c.questions.Add(*intent.Question)
		}
	case connect.IntentQuestionResolved:
		s.c.questions.Remove(intent.ID)
	}
	if strings.TrimSpace(intent.Text) == "" {
		return nil
	}
	cfg, err := loadConfig()
	if err != nil || cfg.Owner == nil {
		return err
	}
	chatID := s.c.routeFor(intent.RunID, cfg.Owner)
	if chatID == "" {
		return nil
	}
	terminal := intent.Kind == connect.IntentResult || intent.Kind == connect.IntentFailed || intent.Kind == connect.IntentStopped
	if terminal {
		defer s.c.clearRoute(intent.RunID)
	}
	parts, err := splitMessage(intent.Text, maxTextBytes)
	if err != nil {
		s.c.base.PublishStatus("error", "WeCom message could not be prepared: "+err.Error())
		return fmt.Errorf("prepare WeCom message: %w", err)
	}
	out := outboundMessage{chatID: chatID, parts: parts, binding: cfg.deliveryBinding()}
	err = out.send(ctx, s.sender)
	if err != nil {
		if !s.c.queueDelivery(out, false) {
			return nil
		}
		s.c.base.PublishStatus("error", "WeCom send deferred until reconnect: "+err.Error())
	}
	return nil
}

const maxPendingMessages = 64

// A send may finish after unpair cleared the queue. Check under the queue
// lock so it cannot restore revoked work. A temporary config read error
// leaves the item pending; send verifies the binding again before each part.
func (c *Connector) queueDelivery(out outboundMessage, retry bool) bool {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	if current, err := out.binding.current(); err == nil && !current {
		return false
	}
	if retry {
		if len(c.pending) >= maxPendingMessages {
			c.pending = c.pending[:maxPendingMessages-1]
		}
		c.pending = append([]outboundMessage{out}, c.pending...)
	} else if len(c.pending) >= maxPendingMessages {
		copy(c.pending, c.pending[1:])
		c.pending[len(c.pending)-1] = out
	} else {
		c.pending = append(c.pending, out)
	}
	return true
}

func (c *Connector) flushPending(ctx context.Context, sender messageSender) {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	for {
		c.pendingMu.Lock()
		if len(c.pending) == 0 {
			c.pendingMu.Unlock()
			return
		}
		out := c.pending[0]
		c.pending = c.pending[1:]
		c.pendingMu.Unlock()
		if err := out.send(ctx, sender); err != nil {
			if !c.queueDelivery(out, true) {
				continue
			}
			return
		}
	}
}
