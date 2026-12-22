//go:build !linux

package main

import (
	"context"
	"errors"
	"io"
)

func haSetupCommand([]string, io.Writer) error { return errors.New("主备模式需要 Linux") }

func haInstaller(_, _, _ string) (int, func(context.Context, string, string, uint64) error, func(context.Context, uint64) error, error) {
	return 0, nil, nil, errors.New("主备模式需要 Linux")
}
