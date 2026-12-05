package notify

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestDeliveryFailureReasonDoesNotExposeWebhookSecrets(t *testing.T) {
	err := &url.Error{Op: "Post", URL: "https://test-private-user:test-private-password@example.test/hook?token=test-private-token", Err: errors.New("connection refused")}
	reason := deliveryFailureReason(err)
	for _, secret := range []string{"test-private-user", "test-private-password", "test-private-token", "example.test"} {
		if strings.Contains(reason, secret) {
			t.Fatalf("diagnostic exposed webhook secret: %s", reason)
		}
	}
	if got := deliveryFailureReason(webhookStatusError(503)); got != "webhook status 503" {
		t.Fatalf("HTTP status lost: %s", got)
	}
}
