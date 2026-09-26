//go:build netbsd || openbsd

package sysinfo

import "runtime"

func collectHost(h *Host)     { h.OS = runtime.GOOS }
func collectTarget(t *Target) {}
