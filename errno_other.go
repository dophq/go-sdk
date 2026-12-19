//go:build !windows

package dopbase

import "syscall"

var (
	refusedErrnos = []error{syscall.ECONNREFUSED}
	resetErrnos   = []error{syscall.ECONNRESET, syscall.EPIPE}
)
