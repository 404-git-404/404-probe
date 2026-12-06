//go:build !linux

package agent

import "context"

func (r *Runner) runPhysicalStallIO(context.Context, *reportIO) {}
