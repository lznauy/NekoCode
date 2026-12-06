package feishu

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"nekocode/interaction/connect"
	controlruntime "nekocode/runtime"
)

// Connector bridges feishu (Lark) and the control runtime: inbound DM
// messages become runtime inputs, outbound runtime events go through the
// connect protocol layer (Translate → Intent → Sink) to the paired chat.
// Feishu cannot edit messages, so the capability set excludes EditMessages:
// no streaming preview (multi-message "streaming" is spam), and no
// event-driven card replacement — approval cards are replaced in the button
// callback instead. The run-state machine, pairing primitives, and shared
// commands come from the shared connect package.
type Connector struct {
	rt   controlruntime.ConnectorRuntime
	base *connect.Base

	questions *connect.QuestionTracker
	menus     *connect.CommandMenus

	// approvals tracks cards in flight (approval ID → view) so button
	// callbacks can render the resolved replacement card.
	approvals sync.Map

	// api holds the SDK client of the running session (set by Start) for
	// the FileDeliverer path, which bypasses the event sink. apiMu guards it
	// against concurrent Start/Stop from management surfaces.
	apiMu sync.Mutex
	api   *feishuClient
}

func New(rt controlruntime.ConnectorRuntime) *Connector {
	return &Connector{
		rt:        rt,
		base:      connect.NewBase(rt, "feishu", "Feishu"),
		questions: connect.NewQuestionTracker(),
		menus:     connect.NewCommandMenus(),
	}
}

func (c *Connector) Name() string { return "feishu" }

func (c *Connector) Start(ctx context.Context) error {
	c.apiMu.Lock()
	defer c.apiMu.Unlock()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if !cfg.configured() {
		return fmt.Errorf("feishu app credentials are not configured")
	}
	if c.base.IsRunning() && c.api.matchesConfig(cfg) {
		return nil
	}
	client := newFeishuClient(cfg.AppID, cfg.AppSecret)
	runCtx, generation, err := c.base.StartDispatch(ctx, eventSink{c: c, client: client})
	if err != nil {
		c.api = nil
		return err
	}
	c.api = client

	c.base.PublishStatus("running", "")
	go c.wsLoop(runCtx, client, generation)
	return nil
}

func (c *Connector) Stop() error {
	c.menus.Clear()
	c.apiMu.Lock()
	c.api = nil
	defer c.apiMu.Unlock()
	return c.base.Stop()
}

// DeliverFile implements protocol.FileDeliverer: uploads a local file and
// sends it as a file message to every paired chat.
func (c *Connector) DeliverFile(ctx context.Context, path string) error {
	c.apiMu.Lock()
	client := c.api
	c.apiMu.Unlock()
	if client == nil {
		return fmt.Errorf("feishu connector is not running")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if !client.matchesConfig(cfg) {
		return errConfigChanged
	}
	chats := cfg.pairedChatIDs()
	if len(chats) == 0 {
		return fmt.Errorf("no paired chat")
	}
	var errs []error
	for _, chatID := range chats {
		if err := client.sendFile(ctx, chatID, path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c *Connector) ConnectorStatusView() controlruntime.ConnectorView {
	cfg, err := loadConfig()
	view := connect.StatusView("feishu", c.base.IsRunning())
	if err != nil {
		view.Status = "error"
		view.Message = err.Error()
		return view
	}
	view.Configured = cfg.configured()
	if cfg.AppID != "" {
		view.Metadata["app_id"] = cfg.AppID
	}
	if owner := cfg.Owner; !owner.IsZero() {
		view.Devices = []controlruntime.ConnectorDeviceView{{
			ID:       owner.UserID,
			Username: owner.Username,
			PairedAt: owner.PairedAt,
			LastSeen: owner.LastSeen,
		}}
	}
	if !view.Configured {
		view.Status = "unconfigured"
		view.Message = "Run /im connect feishu add <app-id> <app-secret> first."
	}
	return view
}

// wsLoop runs the SDK websocket with a reconnect backoff: the SDK
// auto-reconnects transient drops, so a returned error with a live context
// is treated as fatal-but-retryable (e.g. credential or network issues).
func (c *Connector) wsLoop(ctx context.Context, client *feishuClient, generation int) {
	defer c.base.MarkStopped(generation)
	for {
		err := client.serveWS(ctx, func(evtCtx context.Context, ev *larkim.P2MessageReceiveV1) error {
			c.handleMessage(evtCtx, client, ev)
			return nil
		}, func(eventCtx context.Context, ev *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
			cfg, err := loadConfig()
			if ctx.Err() != nil || err != nil || !client.matchesConfig(cfg) {
				return toastResponse("error", "连接已变更，请重新打开卡片"), nil
			}
			return c.handleCardAction(eventCtx, ev)
		})
		if ctx.Err() != nil {
			return
		}
		c.base.PublishStatus("error", fmt.Sprintf("Feishu websocket exited: %v", err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (c *Connector) handleMessage(ctx context.Context, client *feishuClient, ev *larkim.P2MessageReceiveV1) {
	chatID, openID, msgType, text, ok := messageText(ev)
	if !ok {
		return
	}
	if msgType != "text" && msgType != "image" {
		_ = client.sendText(ctx, chatID, fmt.Sprintf("暂不支持的消息类型：%s，请发送文本或图片消息。", msgType))
		return
	}
	text = strings.TrimSpace(text)
	if text == "" && msgType != "image" {
		return
	}

	cfg, paired, err := c.prepareMessage(client, openID, chatID, text)
	if err != nil {
		return
	}
	if paired {
		_ = client.sendText(ctx, chatID, "NekoCode connected. Send a message to control the current session.")
		c.base.PublishStatus("paired", "Feishu connected: "+openID)
		return
	}
	if !cfg.isAllowed(openID) {
		_ = client.sendText(ctx, chatID, "This Feishu account is not connected to NekoCode. Run /im connect feishu pair in NekoCode to bind this account.")
		return
	}

	menuResult := c.menus.HandleText(ctx, c.rt, chatID+"\x00"+openID, text)
	if menuResult.Handled {
		c.sendMenuResult(ctx, client, chatID, openID, menuResult)
		return
	}

	// Shared commands (/stop /help /approve /reject /answer /dismiss), then chat.
	cmds := connect.CommandHandler{RT: c.rt, Questions: c.questions}
	if reply, handled := cmds.Handle(ctx, text); handled {
		_ = client.sendText(ctx, chatID, reply)
		return
	}
	// During-task-safe commands (e.g. /permission, /context) run without a
	// run lifecycle — including while a run is in progress.
	out, start, err := menuResult.PrepareInput(ctx, c.rt, text)
	if err != nil {
		_ = client.sendText(ctx, chatID, "Error: "+err.Error())
		return
	}
	if start == nil {
		if strings.TrimSpace(out) != "" {
			_ = client.sendText(ctx, chatID, out)
		}
		return
	}
	// Image messages: download after the pairing gate (no fetches for
	// strangers) and reference the file via the marker convention shared
	// with the runtime's attachment envelope.
	var images []controlruntime.ImageAttachment
	if msgType == "image" {
		path, label, err := saveImage(ctx, client, ev)
		if err != nil {
			_ = client.sendText(ctx, chatID, "图片下载失败，请重试。")
			return
		}
		text = label
		images = append(images, connect.DownloadedImage(label, path))
	}

	_, err = start(controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "feishu", ID: chatID},
		Sender: controlruntime.SenderRef{ID: openID},
		Text:   text,
		Images: images,
	})
	if err != nil {
		connect.ReleaseImages(images)
		_ = client.sendText(ctx, chatID, "Error: "+err.Error())
	}
}

// saveImage downloads the image of an inbound image message to a temp file
// (the file outlives the run — the model may re-read it via the
// image_understand tool) and returns its path plus the text marker that
// references it.
func saveImage(ctx context.Context, client *feishuClient, ev *larkim.P2MessageReceiveV1) (path, label string, err error) {
	messageID, imageKey, ok := messageImage(ev)
	if !ok {
		return "", "", fmt.Errorf("image message without image_key")
	}
	path, err = connect.DownloadToTemp("nekocode-feishu-*.png", func(dst string) error {
		return client.downloadImage(ctx, messageID, imageKey, dst)
	})
	if err != nil {
		return "", "", err
	}
	return path, fmt.Sprintf("[Image #%s]", messageID), nil
}

// messageSender is the outbound subset of feishuClient the event sink uses;
// feishuClient satisfies it, and tests substitute a fake.
type messageSender interface {
	sendText(ctx context.Context, chatID, text string) error
	sendCard(ctx context.Context, chatID string, card map[string]any) error
	sendImage(ctx context.Context, chatID, path string) error
}

// eventSink is feishu's connect.Sink implementation: cards and buttons are
// available, but messages cannot be edited (EditMessages=false), so the
// dispatcher drops preview intents and feishu never streams. Question
// intents also feed the pending-question tracker so /answer can omit the
// question ID.
type eventSink struct {
	c      *Connector
	client messageSender
}

func (s eventSink) Caps() connect.Capabilities {
	return connect.Capabilities{Buttons: true, RichCards: true, Images: true}
}

func (s eventSink) Post(ctx context.Context, in connect.Intent) error {
	switch in.Kind {
	case connect.IntentApprovalResolved:
		s.c.approvals.Delete(in.ID)
		return nil
	case connect.IntentQuestionResolved:
		s.c.questions.Remove(in.ID)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if client, ok := s.client.(*feishuClient); ok && !client.matchesConfig(cfg) {
		return errConfigChanged
	}
	if in.Kind == connect.IntentQuestion && in.Question != nil {
		s.c.questions.Add(*in.Question)
	}
	for _, chatID := range cfg.pairedChatIDs() {
		if err := s.deliver(ctx, chatID, in); err != nil {
			if ctx.Err() == nil {
				s.c.base.PublishStatus("error", "Feishu message delivery failed: "+err.Error())
			}
			return err
		}
	}
	return nil
}

func (s eventSink) deliver(ctx context.Context, chatID string, in connect.Intent) error {
	switch in.Kind {
	case connect.IntentApproval:
		if view := in.Approval; view != nil && view.ID != "" {
			s.c.approvals.Store(view.ID, *view)
			err := s.client.sendCard(ctx, chatID, approvalCard(*view))
			if err != nil {
				s.c.approvals.Delete(view.ID)
			}
			return s.cardFallback(ctx, chatID, in.Text, err)
		}
		return s.client.sendText(ctx, chatID, in.Text)
	case connect.IntentQuestion, connect.IntentStopped:
		return s.client.sendText(ctx, chatID, in.Text)
	case connect.IntentResult, connect.IntentFailed, connect.IntentSystem:
		var errs []error
		if in.Kind == connect.IntentResult {
			for _, path := range in.Images {
				if err := ctx.Err(); err != nil {
					return errors.Join(append(errs, err)...)
				}
				if err := s.client.sendImage(ctx, chatID, path); err != nil {
					errs = append(errs, fmt.Errorf("send image: %w", err))
				}
			}
		}
		if strings.TrimSpace(in.Text) != "" {
			card := markdownCard(in.Text)
			err := s.client.sendCard(ctx, chatID, card)
			errs = append(errs, s.cardFallback(ctx, chatID, in.Text, err))
		}
		return errors.Join(errs...)
	}
	return nil
}

// A successful fallback delivers the original message.
func (s eventSink) cardFallback(ctx context.Context, chatID, text string, cardErr error) error {
	if cardErr == nil {
		return nil
	}
	if cancelErr := ctx.Err(); cancelErr != nil {
		return cancelErr
	}
	if textErr := s.client.sendText(ctx, chatID, text); textErr != nil {
		return errors.Join(cardErr, textErr)
	}
	return nil
}

// handleCardAction processes approval button clicks: decode the action
// value, gate on the paired owner, decide via the runtime, and answer with
// a toast plus a button-free replacement card.
func (c *Connector) handleCardAction(ctx context.Context, ev *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
	if ev == nil || ev.Event == nil || ev.Event.Action == nil {
		return toastResponse("error", "无法识别的卡片操作"), nil
	}
	if token, _ := ev.Event.Action.Value[valueKeyCommand].(string); token != "" {
		cfg, err := loadConfig()
		if err != nil || ev.Event.Operator == nil || !cfg.isAllowed(ev.Event.Operator.OpenID) {
			return toastResponse("error", "只有已配对的用户才能使用命令菜单"), nil
		}
		if ev.Event.Context == nil || ev.Event.Context.OpenChatID == "" {
			return toastResponse("info", "菜单已失效，请在原会话重新打开。"), nil
		}
		chatID := ev.Event.Context.OpenChatID
		result := c.menus.Select(ctx, c.rt, chatID+"\x00"+ev.Event.Operator.OpenID, token)
		if result.Prompt != nil {
			resp := toastResponse("success", "已选择")
			resp.Card = &larkcallback.Card{Type: "raw", Data: commandMenuCard(result.Prompt)}
			return resp, nil
		}
		if result.Message != "" {
			resp := toastResponse("info", result.Message)
			resp.Card = &larkcallback.Card{Type: "raw", Data: commandMenuResultCard(result.Message)}
			return resp, nil
		}
		if result.Command != "" {
			// Menu submissions of during-task-safe commands take the local
			// path too — otherwise they fail with busy during a run.
			out, local, err := result.Submit(ctx, c.rt, controlruntime.Input{
				Source: controlruntime.SourceRef{Kind: "feishu", ID: chatID},
				Sender: controlruntime.SenderRef{ID: ev.Event.Operator.OpenID},
			})
			if local {
				content := strings.TrimSpace(out)
				if content == "" {
					content = "已执行: " + result.Command
				}
				resp := toastResponse("success", "已执行")
				resp.Card = &larkcallback.Card{Type: "raw", Data: commandMenuResultCard(content)}
				return resp, nil
			}
			if err != nil {
				return toastResponse("error", "命令提交失败: "+err.Error()), nil
			}
			resp := toastResponse("success", "命令已提交")
			resp.Card = &larkcallback.Card{Type: "raw", Data: commandMenuResultCard("已提交: " + result.Command)}
			return resp, nil
		}
		return toastResponse("info", "菜单已失效"), nil
	}
	approvalID, decision, err := decodeCardActionValue(ev.Event.Action.Value)
	if err != nil {
		return toastResponse("error", "无法识别的卡片操作"), nil
	}

	// Approval is fail-closed: both a readable pairing and an identified
	// operator are required before the runtime is called.
	cfg, cfgErr := loadConfig()
	if cfgErr != nil || ev.Event.Operator == nil || !cfg.isAllowed(ev.Event.Operator.OpenID) {
		return toastResponse("error", "只有已配对的用户才能执行审批"), nil
	}

	runtimeDecision, err := connect.ApprovalDecisionFor(decision)
	if err != nil {
		return toastResponse("error", "无法识别的卡片操作"), nil
	}
	// The resolution event may release the cached view before DecideApproval
	// returns. Keep this callback's copy until it renders the replacement.
	cached, _ := c.approvals.Load(approvalID)
	if err := c.rt.DecideApproval(ctx, approvalID, runtimeDecision); err != nil {
		if connect.IsResolvedErr(err) {
			// Double click, or already handled via the /approve text
			// command — not an error worth alarming about.
			c.approvals.Delete(approvalID)
			return toastResponse("info", "该审批已处理"), nil
		}
		return toastResponse("error", "审批失败: "+err.Error()), nil
	}

	resp := toastResponse("success", connect.VerdictForAction(decision))
	c.approvals.Delete(approvalID)
	if view, ok := cached.(controlruntime.ApprovalView); ok {
		resp.Card = &larkcallback.Card{Type: "raw", Data: resolvedCard(view, decision)}
	}
	return resp, nil
}

func (c *Connector) sendMenuResult(ctx context.Context, client messageSender, chatID, openID string, result connect.MenuResult) {
	if result.Prompt != nil {
		if err := client.sendCard(ctx, chatID, commandMenuCard(result.Prompt)); err != nil {
			_ = client.sendText(ctx, chatID, connect.FormatMenu(result.Prompt))
		}
		return
	}
	if result.Message != "" {
		_ = client.sendText(ctx, chatID, result.Message)
		return
	}
	if result.Command == "" {
		return
	}
	out, local, err := result.Submit(ctx, c.rt, controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "feishu", ID: chatID},
		Sender: controlruntime.SenderRef{ID: openID},
	})
	if local {
		if strings.TrimSpace(out) != "" {
			_ = client.sendText(ctx, chatID, out)
		}
		return
	}
	if err != nil {
		_ = client.sendText(ctx, chatID, "Error: "+err.Error())
	}
}
