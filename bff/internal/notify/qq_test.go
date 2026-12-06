package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestQQOutboxDeliveryAndRetry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	calls := make(chan string, 10)
	responses := make(chan string, 4)
	responses <- `{"err_code":40034105,"message":"test-qq-app-secret"}`
	responses <- `{"id":"qq-message-1"}`
	responses <- `{"id":"qq-message-2"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls <- r.URL.Path
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path == "/app/getAppAccessToken" {
			if !json.Valid(body) || !strings.Contains(string(body), `"clientSecret":"test-qq-app-secret"`) {
				t.Error("missing application credentials")
			}
			fmt.Fprint(w, `{"access_token":"test-qq-access-token","expires_in":"7200"}`)
			return
		}
		if r.Header.Get("Authorization") != "QQBot test-qq-access-token" {
			t.Error("missing QQBot authorization")
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil || len(payload) != 2 || payload["msg_type"] != float64(0) || payload["content"] != "【Ding-Butler 告警】火焰告警" {
			t.Errorf("invalid proactive message payload: %s", body)
		}
		select {
		case result := <-responses:
			fmt.Fprint(w, result)
		default:
			t.Error("unexpected extra message request")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	worker := NewWorker(st)
	worker.qq = &qqClient{baseURL: srv.URL, client: srv.Client()}
	const groupCfg = `{"channels":["qq"],"qq_bot":{"app_id":"12345","app_secret":"test-qq-app-secret","target_type":"group","target_openid":"GROUP_OPENID"}}`
	if err := st.PutSetting(ctx, "notifications", groupCfg); err != nil {
		t.Fatal(err)
	}
	item := store.OutboxItem{ID: "qq-group", Channel: QQChannel, PayloadJSON: `{"summary":"火焰告警"}`, Status: "pending"}
	if err := st.EnqueueOutbox(ctx, item); err != nil {
		t.Fatal(err)
	}
	worker.flushOnce(ctx)
	items, err := st.ListOutbox(ctx, 10)
	if err != nil || len(items) != 1 || items[0].Status != "pending" || items[0].Attempts != 1 ||
		items[0].NextAttemptAt <= time.Now().UnixMilli() || !strings.Contains(items[0].LastError, "40034105") || strings.Contains(items[0].LastError, "private-") {
		t.Fatalf("rejected message did not enter retry: %+v, %v", items, err)
	}
	if err := st.RetryOutboxItem(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	worker.flushOnce(ctx)

	privateCfg := strings.NewReplacer(`"group"`, `"private"`, "GROUP_OPENID", "USER_OPENID").Replace(groupCfg)
	if err := st.PutSetting(ctx, "notifications", privateCfg); err != nil {
		t.Fatal(err)
	}
	item.ID = "qq-private"
	if err := st.EnqueueOutbox(ctx, item); err != nil {
		t.Fatal(err)
	}
	worker.flushOnce(ctx)
	items, err = st.ListOutbox(ctx, 10)
	if err != nil || len(items) != 2 || items[0].Status != "sent" || items[1].Status != "sent" {
		t.Fatalf("accepted deliveries not marked sent: %+v, %v", items, err)
	}
	for _, want := range []string{"/app/getAppAccessToken", "/v2/groups/GROUP_OPENID/messages", "/v2/groups/GROUP_OPENID/messages", "/v2/users/USER_OPENID/messages"} {
		select {
		case got := <-calls:
			if got != want {
				t.Fatalf("API path = %s, want %s", got, want)
			}
		default:
			t.Fatalf("missed API request to %s", want)
		}
	}
}

func TestQQBindTargetThroughGateway(t *testing.T) {
	for _, targetType := range []string{"private", "group"} {
		t.Run(targetType, func(t *testing.T) {
			const code = "ABCDEF012345"
			const target = "OPENID0123456789"
			wantEvent, details := "C2C_MESSAGE_CREATE", map[string]any{"author": map[string]string{"user_openid": target}}
			if targetType == "group" {
				wantEvent, details = "GROUP_AT_MESSAGE_CREATE", map[string]any{"group_openid": target}
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/getAppAccessToken":
					fmt.Fprint(w, `{"access_token":"test-token","expires_in":7200}`)
				case "/gateway":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "QQBot test-token" {
						t.Error("missing authenticated gateway request")
					}
					fmt.Fprintf(w, `{"url":"wss://%s/websocket/"}`, r.Host)
				case "/websocket/":
					conn, err := websocket.Accept(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
					defer cancel()
					if err := wsjson.Write(ctx, conn, map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 45000}}); err != nil {
						t.Error(err)
						return
					}
					var frame struct {
						Op   int `json:"op"`
						Data struct {
							Token   string `json:"token"`
							Intents int    `json:"intents"`
						} `json:"d"`
					}
					if err := wsjson.Read(ctx, conn, &frame); err != nil || frame.Op != 2 || frame.Data.Token != "QQBot test-token" || frame.Data.Intents != 1<<25 {
						t.Errorf("unexpected Identify: %+v, %v", frame, err)
						return
					}
					details["content"] = "绑定告警 DIFFERENT"
					for _, event := range []map[string]any{
						{"op": 0, "t": "READY", "s": 1},
						{"op": 0, "t": wantEvent, "s": 2, "d": details},
						{"op": 1},
					} {
						if err := wsjson.Write(ctx, conn, event); err != nil {
							t.Error(err)
							return
						}
					}
					var beat struct{ Op, D int }
					if err := wsjson.Read(ctx, conn, &beat); err != nil || beat.Op != 1 || beat.D != 2 {
						t.Errorf("unexpected heartbeat: %+v, %v", beat, err)
						return
					}
					details["content"] = " 绑定告警 " + code + " "
					if err := wsjson.Write(ctx, conn, map[string]any{"op": 0, "t": wantEvent, "s": 3, "d": details}); err != nil {
						t.Error(err)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := &qqClient{baseURL: srv.URL, client: srv.Client()}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got, err := client.findTarget(ctx, QQSettings{AppID: "12345", AppSecret: "test-qq-app-secret", TargetType: targetType}, code)
			if err != nil || got != target {
				t.Fatalf("bind target = %q, %v", got, err)
			}
		})
	}
}

func TestQQDeliveryRefreshesRejectedToken(t *testing.T) {
	var tokenCalls, messageCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			fmt.Fprintf(w, `{"access_token":"test-qq-access-%d","expires_in":7200}`, tokenCalls.Add(1))
		case "/v2/users/USER_OPENID/messages":
			attempt := messageCalls.Add(1)
			if got, want := r.Header.Get("Authorization"), fmt.Sprintf("QQBot test-qq-access-%d", attempt); got != want {
				t.Errorf("Authorization = %q, want %q", got, want)
			}
			if attempt == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"err_code":11243}`)
				return
			}
			fmt.Fprint(w, `{"id":"sent-message"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := &qqClient{baseURL: srv.URL, client: srv.Client()}
	if err := client.send(context.Background(), QQSettings{AppID: "12345", AppSecret: "test-qq-app-secret", TargetType: "private", TargetOpenID: "USER_OPENID"}, "测试告警"); err != nil {
		t.Fatal(err)
	}
	if tokenCalls.Load() != 2 || messageCalls.Load() != 2 {
		t.Fatalf("token calls=%d, message calls=%d", tokenCalls.Load(), messageCalls.Load())
	}
}
