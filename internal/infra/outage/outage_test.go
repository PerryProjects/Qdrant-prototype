package outage_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/perryprojects/qdrant-prototype/internal/infra/outage"
)

func TestConnectivity(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                      {nil, false},
		"refused connection":       {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		"wrapped network error":    {fmt.Errorf("get: %w", &net.OpError{Op: "read", Err: io.EOF}), true},
		"deadline exceeded":        {context.DeadlineExceeded, true},
		"connection cut mid-reply": {io.ErrUnexpectedEOF, true},
		"closed pooled connection": {driver.ErrBadConn, true},
		"the caller gave up":       {context.Canceled, false},
		"an ordinary error":        {errors.New("syntax error at or near"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := outage.Connectivity(tc.err); got != tc.want {
				t.Fatalf("Connectivity(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
