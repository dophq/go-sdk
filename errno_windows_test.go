package dopbase

import (
	"net"
	"syscall"
	"testing"
)

func TestWinsockErrorsGetTheirCodes(t *testing.T) {
	for _, tc := range []struct {
		errno syscall.Errno
		want  string
	}{
		{10061, codeRefused}, // WSAECONNREFUSED
		{10054, codeReset},   // WSAECONNRESET
		{10053, codeReset},   // WSAECONNABORTED
	} {
		err := &net.OpError{Op: "dial", Err: &net.OpError{Err: tc.errno}}
		if got := networkCode(err); got != tc.want {
			t.Errorf("errno %d: got %s, want %s", tc.errno, got, tc.want)
		}
	}
}
