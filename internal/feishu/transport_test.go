package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

func TestFeishuTransportRequiresExplicitOptIn(t *testing.T) {
	t.Setenv("PMC_FEISHU_APP_ID", "cli_fixture")
	t.Setenv("PMC_FEISHU_APP_SECRET", "fixture-secret")
	t.Setenv("PMC_FEISHU_ENABLED", "")
	if transport, err := NewTransportFromEnv(); err != nil || transport != nil {
		t.Fatalf("Feishu should be disabled without opt-in: %v", err)
	}
	t.Setenv("PMC_FEISHU_ENABLED", "1")
	transport, err := NewTransportFromEnv()
	if err != nil || transport.AppID() != "cli_fixture" || transport.Ready() {
		t.Fatalf("enabled transport should appear unconnected: %v", err)
	}
	t.Setenv("PMC_FEISHU_APP_ID", "")
	if transport, err := NewTransportFromEnv(); transport != nil || err == nil || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatalf("incomplete Feishu credentials should fail with a static error: %v", err)
	}
}

func TestFeishuLongConnectionDeliversOnlyUserChatEvents(t *testing.T) {
	const app = "cli_ws_fixture"
	const appSecret = "ws-fixture-secret"
	fixtureErr := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/callback/ws/endpoint":
			var body struct{ AppID, AppSecret string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.AppID != app || body.AppSecret != appSecret {
				http.Error(w, "unexpected connection bootstrap", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":0,"data":{"URL":"ws://%s/socket?device_id=fixture&service_id=1"}}`, r.Host)
		case "/socket":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				fixtureErr <- err
				return
			}
			defer conn.Close()
			defer func() { _ = conn.SetReadDeadline(time.Now().Add(time.Second)); _, _, _ = conn.ReadMessage() }()
			if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				fixtureErr <- err
				return
			}
			for _, event := range []struct{ id, app, sender, chat string }{
				{"om_bot", app, "bot", "group"}, {"om_cross_app", "cli_other", "user", "p2p"},
				{"om_unknown_chat", app, "user", "unknown"}, {"om_user", app, "user", "group"},
			} {
				if err := sendFixtureEvent(conn, event.id, event.app, event.sender, event.chat); err != nil {
					fixtureErr <- err
					return
				}
			}
			fixtureErr <- nil
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	transport := newWireTransport(app, appSecret, server.URL, server.Client())
	received := make(chan IncomingMessage, 4)
	done := transport.Start(ctx, func(_ context.Context, message IncomingMessage) error {
		received <- message
		return nil
	})
	select {
	case err := <-fixtureErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Feishu websocket fixture did not see event acknowledgments")
	}
	if !transport.Ready() {
		t.Fatal("Feishu transport was not marked ready")
	}
	if len(received) != 1 {
		t.Fatalf("expected one accepted chat event, got %d", len(received))
	}
	msg := <-received
	if msg.ID != "om_user" || msg.ChatID != "oc_fixture" || msg.SenderID != "ou_author" ||
		msg.SenderType != "user" || msg.ChatType != "group" || msg.MessageType != "text" || msg.Text != "hello" || msg.CreatedAt.UnixMilli() != 1764604800000 ||
		len(msg.Mentions) != 1 || msg.Mentions[0].ID != "ou_bot_fixture" || msg.Mentions[0].Type != "bot" {
		t.Fatalf("incorrect incoming chat: %+v", msg)
	}
	cancel()
	select {
	case <-done:
		if transport.Ready() {
			t.Fatal("Feishu transport was still ready after shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Feishu websocket did not stop on context cancellation")
	}
}

func sendFixtureEvent(conn *websocket.Conn, msgID, appID, sender, chat string) error {
	payload := fmt.Sprintf(`{"schema":"2.0","header":{"event_type":"im.message.receive_v1","event_id":"evt_%s","app_id":%q},"event":{"sender":{"sender_type":%q,"sender_id":{"open_id":"ou_author"}},"message":{"message_id":%q,"chat_id":"oc_fixture","chat_type":%q,"message_type":"text","create_time":"1764604800000","content":"{\"text\":\"hello\"}","mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_fixture"},"mentioned_type":"bot"}]}}}`, msgID, appID, sender, msgID, chat)
	frame := &larkws.Frame{
		Method: int32(larkws.FrameTypeData), Service: 1, Payload: []byte(payload),
		Headers: []larkws.Header{{Key: larkws.HeaderType, Value: string(larkws.MessageTypeEvent)}, {Key: larkws.HeaderMessageID, Value: msgID}},
	}
	packet, err := frame.Marshal()
	if err != nil {
		return err
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, packet); err != nil {
		return err
	}
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var response larkws.Frame
		if err := response.Unmarshal(data); err != nil {
			return err
		}
		if response.Method == int32(larkws.FrameTypeControl) {
			continue
		}
		var ack larkws.Response
		if err := json.Unmarshal(response.Payload, &ack); err != nil || ack.StatusCode != 200 {
			return fmt.Errorf("expected Feishu OK acknowledgment, got %d (%v)", ack.StatusCode, err)
		}
		return nil
	}
}

func TestFeishuReplyAndReactionUseOriginalMessage(t *testing.T) {
	const app = "cli_rest_fixture"
	const appSecret = "rest-fixture-secret"
	const accessToken = "rest-fixture-token"
	const replyUUID = "a915d6993591d7f7f8f6d9b2ed11ad34"
	calls := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, "expected POST", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			var request struct {
				AppID     string `json:"app_id"`
				AppSecret string `json:"app_secret"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.AppID != app || request.AppSecret != appSecret {
				http.Error(w, "unexpected token request", http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"code":0,"tenant_access_token":%q,"expire":7200}`, accessToken)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			http.Error(w, "missing synthetic tenant authentication", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/open-apis/im/v1/messages":
			var request struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				UUID      string `json:"uuid"`
				Content   string `json:"content"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || r.URL.Query().Get("receive_id_type") != "chat_id" || request.ReceiveID != "oc_personal" || request.MsgType != "interactive" || request.UUID != replyUUID || !json.Valid([]byte(request.Content)) {
				http.Error(w, "unexpected digest request", http.StatusBadRequest)
				return
			}
			calls <- "card"
			fmt.Fprint(w, `{"code":0,"data":{"message_id":"om_digest"}}`)
		case "/open-apis/im/v1/messages/om_original/reply":
			var request struct {
				MsgType string `json:"msg_type"`
				UUID    string `json:"uuid"`
				Content string `json:"content"`
			}
			var content struct {
				Text string `json:"text"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.MsgType != "text" || request.UUID != replyUUID ||
				json.Unmarshal([]byte(request.Content), &content) != nil || content.Text != "Ready\n准备好了" {
				http.Error(w, "unexpected reply content", http.StatusBadRequest)
				return
			}
			calls <- "reply"
			fmt.Fprint(w, `{"code":0,"data":{"message_id":"om_reply"}}`)
		case "/open-apis/im/v1/messages/om_original/reactions":
			var request struct {
				Reaction struct {
					Emoji string `json:"emoji_type"`
				} `json:"reaction_type"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Reaction.Emoji != "THUMBSUP" {
				http.Error(w, "unexpected reaction content", http.StatusBadRequest)
				return
			}
			calls <- "reaction"
			fmt.Fprint(w, `{"code":0,"data":{"reaction_id":"fixture_reaction"}}`)
		case "/open-apis/im/v1/messages/om_forbidden/reply":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"code":230002,"msg":%q}`, appSecret)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	transport := newWireTransport(app, appSecret, server.URL, server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 2 {
		id, err := transport.Reply(ctx, "om_original", "Ready\n准备好了", replyUUID)
		if err != nil || id != "om_reply" {
			t.Fatalf("Feishu reply did not return its message ID: %q %v", id, err)
		}
	}
	if err := transport.React(ctx, "om_original", "THUMBSUP"); err != nil {
		t.Fatal(err)
	}
	card, err := digestCard([]digestItem{{Label: "Manager 回复", Detail: "一条答复", Priority: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := transport.SendCard(ctx, "oc_personal", card, replyUUID); err != nil || id != "om_digest" {
		t.Fatalf("digest returned %s, %v", id, err)
	}
	if len(calls) != 4 || <-calls != "reply" || <-calls != "reply" || <-calls != "reaction" || <-calls != "card" {
		t.Fatal("Feishu did not receive two requests with the stable UUID and one optional reaction")
	}
	_, err = transport.Reply(ctx, "om_forbidden", "test", replyUUID)
	var rejected *FeishuAPIError
	if !errors.As(err, &rejected) || rejected.HTTPStatus != http.StatusForbidden || rejected.Code != 230002 || strings.Contains(err.Error(), appSecret) {
		t.Fatalf("Feishu rejection did not preserve safe error codes: %v", err)
	}
}

func TestIncomingCodeFormattedPairCommand(t *testing.T) {
	const command = "/pmc pair ABCDEFG234567"
	for _, item := range []struct{ name, content, want string }{
		{"inline", `{"title":"","content":[[{"tag":"text","style":["code"],"text":"/pmc pair ABCDEFG234567"}]]}`, command},
		{"localized code block", `{"zh_cn":{"title":"","content":[[{"tag":"code_block","language":"PlainText","text":"/pmc pair ABCDEFG234567\n"}]]}}`, command},
		{"ordinary post", `{"content":[[{"tag":"text","text":"你好"}]]}`, ""},
		{"attachment", `{"content":[[{"tag":"text","text":"/pmc pair ABCDEFG234567"},{"tag":"img"}]]}`, ""},
		{"another paragraph", `{"content":[[{"tag":"text","text":"/pmc pair ABCDEFG234567"}],[{"tag":"text","text":"example"}]]}`, ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			var event larkim.P2MessageReceiveV1
			data := fmt.Sprintf(`{"schema":"2.0","header":{"app_id":"app"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"ou"}}, "message":{"message_id":"om_original","chat_id":"oc","chat_type":"p2p","message_type":"post","content":%q}}}`, item.content)
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				t.Fatal(err)
			}
			msg, ok := incomingMessage("app", &event)
			if !ok || msg.MessageType != "post" || msg.Text != item.want {
				t.Fatal(msg, ok)
			}
		})
	}
}
