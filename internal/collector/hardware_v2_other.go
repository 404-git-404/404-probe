//go:build !linux

package collector

import "404-probe/internal/protocol"

func ReadHardwareV2() protocol.HardwareInfo { return ReadHardware(0) }

func ReadPhysicalDisks() ([]protocol.PhysicalDisk, error) { return nil, nil }
