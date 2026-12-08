//go:build !unix

package main

import "os/exec"

// CommandContext supplies direct process cancellation on other platforms.
func setupCLICancel(_ *exec.Cmd) {}
