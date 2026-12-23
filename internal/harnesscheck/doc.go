// Package harnesscheck implements the harness drift check: a committed
// registry of validated harness releases, a committed corpus and canary per
// harness, the store-free lane that ingests them, the pure verdict projection
// that turns results into issues and a run name, and the reporter that files
// issues or opens bump pull requests from that verdict.
package harnesscheck
