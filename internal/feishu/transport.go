package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

// IncomingMessage contains the Feishu data needed to authenticate and route an
// incoming chat message. SenderID and mention IDs are app-scoped open IDs.
type IncomingMessage struct {
	ID, ChatID, ChatType              string
	SenderID, SenderType, MessageType string
	Text, ParentID, RootID, ThreadID  string
	EventID, AppID                    string
	CreatedAt                         time.Time
	Mentions                          []Mention
}

type Mention struct {
	ID, Key, Type string
}

// WireTransport connects to one dedicated Feishu internal custom app.
type WireTransport struct {
	appID, appSecret, origin string
	httpClient               *http.Client
	im                       *larkim.V1
	once                     sync.Once
	done                     chan struct{}
	ready                    atomic.Bool
}

// NewTransportFromEnv returns nil when Feishu has not been enabled. It copies
// the application credentials once and never reads them from the environment again.
func NewTransportFromEnv() (*WireTransport, error) {
	cfg, _, err := envPreferences()
	if err != nil {
		return nil, err
	}
	return configuredWire(cfg)
}

const feishuAPIOrigin = "https://open.feishu.cn"

func feishuHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newWireTransport(appID, appSecret, origin string, client *http.Client) *WireTransport {
	sdk := lark.NewClient(appID, appSecret, lark.WithOpenBaseUrl(origin), lark.WithHttpClient(client), lark.WithLogger(silentSDKLogger{}))
	return &WireTransport{
		appID: appID, appSecret: appSecret, origin: origin, httpClient: client,
		im: sdk.Im.V1, done: make(chan struct{}),
	}
}

func (t *WireTransport) AppID() string { return t.appID }
func (t *WireTransport) Ready() bool   { return t.ready.Load() }

// Start receives events until shutdown. Feishu retries events for which the
// handler returns an error. The handler must store accepted work before returning.
func (t *WireTransport) Start(ctx context.Context, handle func(context.Context, IncomingMessage) error) <-chan struct{} {
	t.once.Do(func() {
		go func() {
			defer close(t.done)
			defer t.ready.Store(false)
			if handle == nil {
				slog.WarnContext(ctx, "Feishu long connection requires an event handler")
				return
			}
			events := dispatcher.NewEventDispatcher("", "").
				OnP2MessageReceiveV1(func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
					incoming, ok := incomingMessage(t.appID, event)
					if !ok {
						return nil
					}
					return handle(ctx, incoming)
				})
			events.InitConfig(larkevent.WithLogger(silentSDKLogger{}))
			ws := larkws.NewClient(t.appID, t.appSecret,
				larkws.WithDomain(t.origin), larkws.WithHttpClient(t.httpClient),
				larkws.WithEventHandler(events), larkws.WithLogger(silentSDKLogger{}),
				larkws.WithAutoReconnect(true),
				larkws.WithOnReady(func() { t.ready.Store(true) }),
				larkws.WithOnReconnected(func() { t.ready.Store(true) }),
				larkws.WithOnDisconnected(func() { t.ready.Store(false) }),
				larkws.WithOnReconnecting(func() { t.ready.Store(false) }),
			)
			if err := ws.Start(ctx); err != nil && ctx.Err() == nil {
				var setup *larkws.ClientError
				if errors.As(err, &setup) {
					slog.WarnContext(ctx, "Feishu long connection stopped", "code", setup.Code)
				} else {
					slog.WarnContext(ctx, "Feishu long connection stopped")
				}
			}
		}()
	})
	return t.done
}

func incomingMessage(appID string, event *larkim.P2MessageReceiveV1) (IncomingMessage, bool) {
	var result IncomingMessage
	if event == nil || event.EventV2Base == nil || event.EventV2Base.Header == nil ||
		event.EventV2Base.Header.AppID != appID || event.Event == nil {
		return result, false
	}
	sender, message := event.Event.Sender, event.Event.Message
	if sender == nil || sender.SenderId == nil || message == nil || deref(sender.SenderType) != "user" {
		return result, false
	}
	result = IncomingMessage{
		EventID: event.EventV2Base.Header.EventID, AppID: appID, ID: deref(message.MessageId),
		ChatID: deref(message.ChatId), ChatType: deref(message.ChatType),
		SenderID: deref(sender.SenderId.OpenId), SenderType: "user",
		MessageType: deref(message.MessageType), ParentID: deref(message.ParentId),
		RootID: deref(message.RootId), ThreadID: deref(message.ThreadId),
	}
	if !messageIDPattern.MatchString(result.ID) || result.ChatID == "" || result.SenderID == "" ||
		(result.ChatType != "p2p" && result.ChatType != "group") {
		return IncomingMessage{}, false
	}
	if result.MessageType == "text" {
		var content struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(deref(message.Content)), &content); err != nil {
			return IncomingMessage{}, false
		}
		result.Text = content.Text
	} else if result.MessageType == "post" {
		result.Text = pairedPostCommand(deref(message.Content))
	}
	if millis, err := strconv.ParseInt(deref(message.CreateTime), 10, 64); err == nil && millis > 0 {
		result.CreatedAt = time.UnixMilli(millis).UTC()
	}
	for _, mention := range message.Mentions {
		if mention != nil && mention.Id != nil {
			result.Mentions = append(result.Mentions, Mention{ID: deref(mention.Id.OpenId), Key: deref(mention.Key), Type: deref(mention.MentionedType)})
		}
	}
	return result, true
}

var (
	messageIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	replyUUIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// FeishuAPIError exposes service codes without returning remote payloads.
type FeishuAPIError struct {
	HTTPStatus int
	Code       int
	operation  string
}

func (e *FeishuAPIError) Error() string {
	return fmt.Sprintf("Feishu %s failed (HTTP %d, code %d)", e.operation, e.HTTPStatus, e.Code)
}

// Reply adds a text reply to the original message. The caller persists and
// reuses the same UUID; Feishu's deduplication window is one hour.
func (t *WireTransport) Reply(ctx context.Context, originalMessageID, text, uuid string) (string, error) {
	if !messageIDPattern.MatchString(originalMessageID) || !replyUUIDPattern.MatchString(uuid) || strings.TrimSpace(text) == "" {
		return "", errors.New("Feishu reply requires a message ID, reply text and a stable UUID")
	}
	content, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	request := larkim.NewReplyMessageReqBuilder().MessageId(originalMessageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().MsgType("text").Content(string(content)).Uuid(uuid).Build()).Build()
	response, err := t.im.Message.Reply(ctx, request)
	if err != nil {
		return "", safeRequestError(ctx, "reply", err)
	}
	if status := response.StatusCode; status < 200 || status >= 300 || !response.Success() {
		return "", &FeishuAPIError{HTTPStatus: status, Code: response.Code, operation: "reply"}
	}
	if response.Data == nil || deref(response.Data.MessageId) == "" {
		return "", errors.New("Feishu reply returned no message receipt")
	}
	return deref(response.Data.MessageId), nil
}

// React adds a short acknowledgment to the original message when enabled by
// the caller. A reaction failure does not affect the reply request.
func (t *WireTransport) React(ctx context.Context, originalMessageID, emoji string) error {
	if !messageIDPattern.MatchString(originalMessageID) || strings.TrimSpace(emoji) == "" {
		return errors.New("Feishu reaction requires a message ID and an emoji type")
	}
	request := larkim.NewCreateMessageReactionReqBuilder().MessageId(originalMessageID).
		Body(larkim.NewCreateMessageReactionReqBodyBuilder().ReactionType(larkim.NewEmojiBuilder().EmojiType(emoji).Build()).Build()).Build()
	response, err := t.im.MessageReaction.Create(ctx, request)
	if err != nil {
		return safeRequestError(ctx, "reaction", err)
	}
	if status := response.StatusCode; status < 200 || status >= 300 || !response.Success() {
		return &FeishuAPIError{HTTPStatus: status, Code: response.Code, operation: "reaction"}
	}
	return nil
}

func safeRequestError(ctx context.Context, operation string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var rejected *larkcore.CodeError
	if errors.As(err, &rejected) {
		return &FeishuAPIError{Code: rejected.Code, operation: operation}
	}
	var rejectedValue larkcore.CodeError
	if errors.As(err, &rejectedValue) {
		return &FeishuAPIError{Code: rejectedValue.Code, operation: operation}
	}
	return fmt.Errorf("Feishu %s request did not return a usable response", operation)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// The SDK may log full event payloads or remote descriptions. PMC reports
// connection state and safe API codes at its own boundary instead.
type silentSDKLogger struct{}

func (silentSDKLogger) Debug(context.Context, ...any) {}
func (silentSDKLogger) Info(context.Context, ...any)  {}
func (silentSDKLogger) Warn(context.Context, ...any)  {}
func (silentSDKLogger) Error(context.Context, ...any) {}

// SendCard posts one interactive digest to the selected group.
func (t *WireTransport) SendCard(ctx context.Context, chatID, content, uuid string) (string, error) {
	request := larkim.NewCreateMessageReqBuilder().ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().ReceiveId(chatID).MsgType("interactive").Content(content).Uuid(uuid).Build()).Build()
	response, err := t.im.Message.Create(ctx, request)
	if err != nil {
		return "", safeRequestError(ctx, "send card", err)
	}
	if status := response.StatusCode; status < 200 || status >= 300 || !response.Success() {
		return "", &FeishuAPIError{Code: response.Code, HTTPStatus: status, operation: "send card"}
	}
	if response.Data == nil || deref(response.Data.MessageId) == "" {
		return "", errors.New("Feishu card returned no message receipt")
	}
	return deref(response.Data.MessageId), nil
}

// pairedPostCommand accepts only a standalone pairing command pasted by the
// Feishu editor (inline text/code or one code block). Other posts stay inert.
func pairedPostCommand(raw string) string {
	if len(raw) > maxInput {
		return ""
	}
	type paragraph struct {
		Title   string                         `json:"title"`
		Content [][]struct{ Tag, Text string } `json:"content"`
	}
	var post paragraph
	if json.Unmarshal([]byte(raw), &post) != nil {
		return ""
	}
	if post.Content == nil {
		var locales map[string]paragraph
		if json.Unmarshal([]byte(raw), &locales) != nil || len(locales) != 1 {
			return ""
		}
		for _, p := range locales {
			post = p
		}
	}
	if strings.TrimSpace(post.Title) != "" || len(post.Content) != 1 {
		return ""
	}
	var line strings.Builder
	for _, part := range post.Content[0] {
		if part.Tag != "text" && part.Tag != "code_block" {
			return ""
		}
		line.WriteString(part.Text)
	}
	text := strings.TrimSpace(line.String())
	if code, pair := addressedPair(text); !pair || code == "" {
		return ""
	}
	return text
}
