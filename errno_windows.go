package dopbase

import "syscall"

// Winsock reports its own error numbers, which syscall.ECONNREFUSED and
// syscall.ECONNRESET don't match on Windows. The numbers come from winerror.h.
var (
	refusedErrnos = []error{syscall.ECONNREFUSED, syscall.Errno(10061)}                                     // WSAECONNREFUSED
	resetErrnos   = []error{syscall.ECONNRESET, syscall.EPIPE, syscall.WSAECONNRESET, syscall.Errno(10053)} // WSAECONNABORTED
)
