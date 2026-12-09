package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestUnconfiguredChannelsFailDelivery(t *testing.T) {
	w := NewWorker(nil)
	for _, ch := range []string{"webhook", "feishu", "unsupported"} {
		if err := w.deliver(context.Background(), store.OutboxItem{Channel: ch, PayloadJSON: `{}`}, Settings{}); err == nil {
			t.Errorf("%s was incorrectly marked delivered", ch)
		}
	}
}

func TestWebhookRedirectIsNotDeliverySuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusFound) }))
	defer srv.Close()
	w := NewWorker(nil)
	if err := w.postJSON(context.Background(), srv.URL, map[string]any{}); err == nil {
		t.Fatal("redirect without destination was marked delivered")
	}
}

func TestFeishuApplicationErrorsAreRetried(t *testing.T) {
	for _, tc := range []struct {
		body string
		fail bool
	}{{`{"code":0}`, false}, {`{"StatusCode":0}`, false}, {`{"code":19021,"msg":"sign match fail"}`, true}, {`{}`, true}} {
		t.Run(tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.body)) }))
			defer srv.Close()
			err := NewWorker(nil).deliver(context.Background(), store.OutboxItem{Channel: "feishu", PayloadJSON: `{}`}, Settings{FeishuWebhook: srv.URL})
			if (err != nil) != tc.fail {
				t.Fatalf("response=%s err=%v", tc.body, err)
			}
		})
	}
}

func TestAlertDeepLinkDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, base, channel, expected string
	}{
		{"webhook", "https://console.example:8443/", "webhook", `"event_url":"https://console.example:8443/events/event%20id"`},
		{"feishu", "https://console.example", "feishu", `"href":"https://console.example/events/event%20id"`},
		{"no base", "", "feishu", `"msg_type":"text"`},
		{"invalid base", "https://secret@console.example?token=secret", "webhook", `{"summary":"example"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				payload <- string(body)
				w.Write([]byte(`{"code":0}`))
			}))
			defer srv.Close()
			worker := NewWorker(nil).WithConsolePublicBase(tc.base)
			item := store.OutboxItem{Channel: tc.channel, BusinessEventID: "event id", PayloadJSON: `{"summary":"example"}`}
			if err := worker.deliver(context.Background(), item, Settings{WebhookURL: srv.URL, FeishuWebhook: srv.URL}); err != nil {
				t.Fatal(err)
			}
			received := <-payload
			if !strings.Contains(received, tc.expected) || !strings.Contains(received, "example") || strings.Contains(received, "secret") {
				t.Fatalf("unexpected delivered payload: %s", received)
			}
		})
	}
}
