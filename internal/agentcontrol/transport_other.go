//go:build !linux && !windows

package agentcontrol

import (
	"context"
	"errors"
	"net"
)

var errPlatform = errors.New("Agent CLI currently supports Windows and Linux")

func listen(string) (net.Listener, error)            { return nil, errPlatform }
func dial(context.Context, string) (net.Conn, error) { return nil, errPlatform }
