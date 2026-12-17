package qqbot

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"nekocode/adapter/connect"
	controlruntime "nekocode/runtime"
)

// Connector 通过腾讯官方 QQ 机器人开放平台把 QQ 桥接到控制 runtime：
// 入站消息（群 @ / C2C 私聊，平台已做触发过滤，全部受理）成为 runtime
// 输入，出站经 connect 协议层（Translate → Intent → Sink）投递到已知会话。
// QQ 不能编辑消息，能力集为空：不接收流式预览，交互走斜杠命令。
type Connector struct {
	rt   controlruntime.ConnectorRuntime
	base *connect.Base

	questions *connect.QuestionTracker
	menus     *connect.CommandMenus

	lifecycleMu sync.Mutex
	lastConfig  Config
	mu          sync.Mutex
	chats       map[string]chatSession // 已知会话（受理入站消息时记录）
}

func New(rt controlruntime.ConnectorRuntime) *Connector {
	return &Connector{
		rt:        rt,
		base:      connect.NewBase(rt, "qqbot", "QQBot"),
		questions: connect.NewQuestionTracker(),
		menus:     connect.NewCommandMenus(),
		chats:     make(map[string]chatSession),
	}
}

func (c *Connector) Name() string { return "qqbot" }

func (c *Connector) Start(ctx context.Context) error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	return c.startLocked(ctx, cfg)
}

func (c *Connector) startLocked(ctx context.Context, cfg Config) error {
	if !cfg.configured() {
		return fmt.Errorf("qqbot app credentials are not configured")
	}
	if c.base.IsRunning() && c.lastConfig.AppID == cfg.AppID && c.lastConfig.AppSecret == cfg.AppSecret && c.lastConfig.Sandbox == cfg.Sandbox {
		return nil
	}
	if c.base.IsRunning() {
		if err := c.stopLocked(); err != nil {
			return err
		}
	}
	if c.lastConfig.AppID != cfg.AppID || c.lastConfig.Sandbox != cfg.Sandbox {
		c.clearRoutes()
	}
	c.lastConfig = cfg
	// base 会脱离调用方 ctx（可能是单次 HTTP 请求）并取消上一轮运行。
	client := newAPIClient(cfg.AppID, cfg.AppSecret, cfg.Sandbox)
	runCtx, generation, err := c.base.StartDispatch(ctx, eventSink{c: c, client: client})
	if err != nil {
		return err
	}

	c.base.PublishStatus("running", "")
	go c.wsLoop(runCtx, client, generation)
	return nil
}

func (c *Connector) Stop() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	return c.stopLocked()
}

func (c *Connector) stopLocked() error {
	c.menus.Clear()
	return c.base.Stop()
}

func (c *Connector) clearRoutes() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.chats)
	c.questions.Clear()
	c.menus.Clear()
}

func (c *Connector) ConnectorStatusView() controlruntime.ConnectorView {
	cfg, err := loadConfig()
	view := connect.StatusView("qqbot", c.base.IsRunning())
	if err != nil {
		view.Status = "error"
		view.Message = err.Error()
		return view
	}
	view.Configured = cfg.configured()
	if cfg.AppID != "" {
		view.Metadata["app_id"] = cfg.AppID
	}
	view.Metadata["sandbox"] = cfg.Sandbox
	if !view.Configured {
		view.Status = "unconfigured"
		view.Message = "Run /im connect qqbot add <appid> <appsecret> first."
	}
	return view
}

// wsLoop 维持 gateway 连接：断线后指数退避重连（上限 30s），ctx 取消则退出。
// session 跨重连保留 sessionID/lastSeq，优先 Resume 续传。
func (c *Connector) wsLoop(ctx context.Context, client *apiClient, generation int) {
	defer c.base.MarkStopped(generation)
	session := &gatewaySession{client: client}
	backoff := time.Second
	for {
		err := session.run(ctx, func(msg inboundMessage) {
			c.handleMessage(ctx, client, msg)
		}, func() {
			c.base.PublishStatus("running", "QQBot gateway ready.")
		})
		if ctx.Err() != nil {
			return
		}
		c.base.PublishStatus("error", fmt.Sprintf("QQBot gateway disconnected: %v", err))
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

func (c *Connector) handleMessage(ctx context.Context, client *apiClient, msg inboundMessage) {
	// 受理后记录会话与触发消息 id，出站事件据此投递被动回复。
	if !c.rememberChat(ctx, msg) {
		return
	}

	text := msg.text
	if text == "" && len(msg.imageURLs) == 0 {
		return
	}
	menuResult := c.menus.HandleText(ctx, c.rt, msg.menuScope(), text)
	if menuResult.Handled {
		switch {
		case menuResult.Prompt != nil:
			c.reply(ctx, client, msg, connect.FormatMenu(menuResult.Prompt))
		case menuResult.Message != "":
			c.reply(ctx, client, msg, menuResult.Message)
		case menuResult.Command != "":
			out, local, err := menuResult.Submit(ctx, c.rt, controlruntime.Input{
				Source: controlruntime.SourceRef{Kind: "qqbot", ID: msg.sourceID()},
				Sender: controlruntime.SenderRef{ID: msg.authorID},
			})
			if local {
				c.reply(ctx, client, msg, out)
				return
			}
			if err != nil {
				c.reply(ctx, client, msg, "错误: "+err.Error())
			}
		}
		return
	}

	// 共享命令（/stop /help /approve /always /reject /answer /dismiss），
	// 其余文本作为消息提交给 runtime。
	cmds := connect.CommandHandler{RT: c.rt, Questions: c.questions}
	if reply, handled := cmds.Handle(ctx, text); handled {
		c.reply(ctx, client, msg, reply)
		return
	}
	out, start, err := menuResult.PrepareInput(ctx, c.rt, text)
	if err != nil {
		c.reply(ctx, client, msg, "错误: "+err.Error())
		return
	}
	if start == nil {
		c.reply(ctx, client, msg, out)
		return
	}
	// 图片附件：下载到本地并通过共享的 [Image #N] marker 约定引用。
	// 带文本的消息在图片下载失败时保留原文本继续；纯图全部下载失败
	// 则回复失败提示，而不是静默丢弃。
	var images []controlruntime.ImageAttachment
	for i, rawURL := range msg.imageURLs {
		path, err := connect.DownloadImageToTemp(ctx, rawURL, "nekocode-qqbot-*.jpg")
		if err != nil {
			continue
		}
		marker := fmt.Sprintf("[Image #%s-%d]", msg.msgID, i)
		text, images = connect.AppendDownloadedImage(text, images, marker, path)
	}
	if text == "" {
		c.reply(ctx, client, msg, "图片下载失败，请重发。")
		return
	}
	_, err = start(controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "qqbot", ID: msg.sourceID()},
		Sender: controlruntime.SenderRef{ID: msg.authorID},
		Text:   text,
		Images: images,
	})
	if err != nil {
		connect.ReleaseImages(images)
		c.reply(ctx, client, msg, "错误: "+err.Error())
	}
}

// reply 回发触发会话；入站触发的回复必带触发消息 id（被动回复窗口内）。
func (c *Connector) reply(ctx context.Context, client *apiClient, msg inboundMessage, text string) {
	if text == "" {
		return
	}
	_ = sendChat(ctx, client, msg.chatKind, msg.chatID, text, msg.msgID)
}

// sendChat 按会话类型发文本；msgID 非空时作为被动回复携带。
func sendChat(ctx context.Context, client *apiClient, kind, id, text, msgID string) error {
	if kind == "group" {
		return client.sendGroupMessage(ctx, id, text, msgID)
	}
	return client.sendC2CMessage(ctx, id, text, msgID)
}

// eventSink 是 QQ 的 connect.Sink 实现：能力集为空（纯文本广播），
// 问题意图顺带维护待答问题跟踪，/answer 因此可以省略 question id。
type eventSink struct {
	c      *Connector
	client *apiClient
}

func (s eventSink) Caps() connect.Capabilities { return connect.Capabilities{} }

func (s eventSink) Post(ctx context.Context, in connect.Intent) error {
	s.c.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.c.mu.Unlock()
		return err
	}
	switch in.Kind {
	case connect.IntentQuestion:
		if in.Question != nil {
			s.c.questions.Add(*in.Question)
		}
	case connect.IntentQuestionResolved:
		s.c.questions.Remove(in.ID)
	}
	s.c.mu.Unlock()
	if in.Text == "" {
		return nil
	}
	s.broadcast(ctx, in.Text)
	return nil
}

// broadcast 向所有已知会话投递文本：带被动回复窗口内的 msg_id，
// 过期则尝试主动消息；失败写进 connector 状态。
func (s eventSink) broadcast(ctx context.Context, text string) {
	now := time.Now()
	for _, chat := range s.c.knownChats() {
		msgID := chat.freshMsgID(now)
		if err := sendChat(ctx, s.client, chat.kind, chat.id, text, msgID); err != nil {
			s.c.base.PublishStatus("error", fmt.Sprintf("QQBot send to %s:%s failed: %v", chat.kind, chat.id, err))
		}
	}
}

func (c *Connector) rememberChat(ctx context.Context, msg inboundMessage) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	c.chats[msg.sourceID()] = chatSession{
		kind:  msg.chatKind,
		id:    msg.chatID,
		msgID: msg.msgID,
		msgAt: time.Now(),
	}
	return true
}

func (c *Connector) knownChats() []chatSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Collect(maps.Values(c.chats))
}
