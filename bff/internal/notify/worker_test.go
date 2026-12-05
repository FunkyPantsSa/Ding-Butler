package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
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
