package ingest

import "syscall"

// The syscall package names none of these: ERROR_HANDLE_DISK_FULL,
// ERROR_DISK_FULL and ERROR_DISK_QUOTA_EXCEEDED.
var diskFullErrnos = []error{syscall.Errno(39), syscall.Errno(112), syscall.Errno(1295)}
