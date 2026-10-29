//go:build !linux

package sniffer

import (
	"context"
	"errors"
)

func (s *Sniffer) Run(ctx context.Context) error {
	return errors.New("sniffer: AF_PACKET is only supported on linux")
}
