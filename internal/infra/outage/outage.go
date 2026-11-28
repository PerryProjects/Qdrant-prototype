// Package outage recognises errors that mean "the other side is not reachable right now" (network failures,
// timeouts, a connection that went away). Work that fails like this should wait and be retried; it says
// nothing about the item being processed.
package outage

import (
	"database/sql/driver"
	"errors"
	"io"
	"net"
)

// Connectivity reports whether err is a network-level failure: an unreachable host, a refused or reset
// connection, a timeout, or a connection closed in the middle of a response.
func Connectivity(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, driver.ErrBadConn)
}
