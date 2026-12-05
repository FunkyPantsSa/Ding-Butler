package observability

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
)

func TestErrorKindDoesNotExposeExternalErrorContents(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&url.Error{Op: "Get", URL: "rtsp://test-user:test-secret@camera/?token=test-secret", Err: context.DeadlineExceeded}, "timeout"},
		{minio.ErrorResponse{StatusCode: 403, Message: "secret-credential", BucketName: "secret-bucket"}, "storage_http_403"},
		{fmt.Errorf("source=secret-url"), "operation_failed"},
	} {
		if got := ErrorKind(tc.err); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestRequestIDRejectsUnboundedAndUnsafeHeaderValues(t *testing.T) {
	if RequestID("request_123.test-abc") != "request_123.test-abc" {
		t.Fatal("valid request identifier replaced")
	}
	for _, value := range []string{"", "secret\nnew-log", "Bearer secret", strings.Repeat("a", 129)} {
		got := RequestID(value)
		if got == value || len(got) != 36 || strings.Contains(got, "secret") {
			t.Fatalf("unsafe request identifier retained: %q", got)
		}
	}
}
