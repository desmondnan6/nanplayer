//go:build !android

package main

import (
	"context"
	"errors"
)

func canInstallInApp() bool { return false }

func installAPK(context.Context, string) error { return errors.ErrUnsupported }
