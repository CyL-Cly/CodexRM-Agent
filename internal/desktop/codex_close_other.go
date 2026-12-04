//go:build !windows

package desktop

import "context"

func CanCloseCodex() bool { return false }

func CloseCodex(context.Context, string) (bool, error) { return false, nil }
