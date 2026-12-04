//go:build !linux

package agent

import "syscall"

func benchmarkSysProcAttr() *syscall.SysProcAttr { return nil }
