package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestSendQQLifecycleUsesConfiguredGroupAndRequiresProviderReceipt(t *testing.T) {
	var messages []string
	var messagesMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"test-fixture-token","expires_in":3600}`))
		case "/v2/groups/group-fixture/messages":
			var message qqMessage
			if r.Header.Get("Authorization") != "QQBot test-fixture-token" || json.NewDecoder(r.Body).Decode(&message) != nil || message.Media != nil {
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			messagesMu.Lock()
			defer messagesMu.Unlock()
			messages = append(messages, message.Content)
			if len(messages) > 3 {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"fixture-receipt"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := qqClient{client: server.Client(), baseURL: server.URL}
	raw := `{"channels":["qq"],"qq_bot":{"app_id":"123","app_secret":"test-fixture-secret","target_type":"group","target_openid":"group-fixture","include_snapshot":true,"wait_for_snapshot":true}}`
	read := func(ctx context.Context, key string) (string, error) {
		if key != "notifications" {
			return "", errors.New("wrong settings key")
		}
		return raw, nil
	}
	for _, event := range []LifecycleEvent{LifecycleStarted, LifecycleStopped, LifecycleUpdated} {
		if err := client.sendLifecycle(context.Background(), read, event, "release.fixture"); err != nil {
			t.Fatal(err)
		}
	}
	messagesMu.Lock()
	got := strings.Join(messages, "\n")
	messagesMu.Unlock()
	if got != "【Ding-Butler 运维】服务已启动。\n【Ding-Butler 运维】服务已正常下线。\n【Ding-Butler 运维】服务更新成功，已通过健康检查。版本：release.fixture" {
		t.Fatalf("unexpected notifications: %q", got)
	}
	if err := client.sendLifecycle(context.Background(), read, LifecycleUpdated, "release.fixture"); err == nil {
		t.Fatal("missing QQ message ID accepted as delivery")
	}
	raw = strings.Replace(raw, `"group"`, `"private"`, 1)
	err := client.sendLifecycle(context.Background(), read, LifecycleStarted, "")
	messagesMu.Lock()
	defer messagesMu.Unlock()
	if !errors.Is(err, errQQGroupUnavailable) || len(messages) != 4 {
		t.Fatalf("lifecycle sent to private receiver: %v", err)
	}
}
