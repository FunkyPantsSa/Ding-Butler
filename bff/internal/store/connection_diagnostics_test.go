package store

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/lib/pq"
)

func TestConnectionFailureReasonsKeepCredentialsPrivate(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&pq.Error{Code: "28P01", Message: "password private-password for private-user"}, "SQLSTATE=28P01 invalid_password"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, "connection refused"},
		{&net.OpError{Op: "listen", Net: "tcp", Err: syscall.EADDRINUSE}, "address already in use"},
		{context.DeadlineExceeded, "timeout"},
		{&net.DNSError{Err: "private-host", Name: "private-host"}, "DNS"},
		{errors.New("WRONGPASS private-password"), "Redis authentication failed"},
		{errors.New("private-password unknown server error"), "authentication failed"},
	} {
		got := ConnectionFailureReason(tc.err)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private-") {
			t.Fatalf("reason=%q want %q without private details", got, tc.want)
		}
	}
}
