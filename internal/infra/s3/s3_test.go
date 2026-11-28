package s3_test

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"

	"github.com/perryprojects/qdrant-prototype/internal/infra/s3"
)

func TestOutagesAreMarkedAndOrdinaryErrorsAreNot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"service unavailable": {minio.ErrorResponse{StatusCode: http.StatusServiceUnavailable}, true},
		"internal error":      {minio.ErrorResponse{StatusCode: http.StatusInternalServerError}, true},
		"throttled":           {minio.ErrorResponse{StatusCode: http.StatusTooManyRequests}, true},
		"refused connection":  {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		"access denied":       {minio.ErrorResponse{StatusCode: http.StatusForbidden}, false},
		"bad request":         {minio.ErrorResponse{StatusCode: http.StatusBadRequest}, false},
		"some other error":    {errors.New("bad object"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := s3.Wrap("s3: get %q", "images/a", tc.err)
			if got := errors.Is(err, s3.ErrUnavailable); got != tc.want {
				t.Fatalf("errors.Is(.., ErrUnavailable) = %v, want %v (%v)", got, tc.want, err)
			}
			if !strings.Contains(err.Error(), `"images/a"`) || !errors.Is(err, tc.err) {
				t.Fatalf("the key and the cause must stay visible: %v", err)
			}
		})
	}
}
