//go:build !windows

package ingest

import "syscall"

var diskFullErrnos = []error{syscall.ENOSPC, syscall.EDQUOT}
