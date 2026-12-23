//go:build android

package main

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
)

func canInstallInApp() bool {
	return mygo.Native("apkinstall").Available()
}

func installAPK(ctx context.Context, path string) error {
	if !canInstallInApp() {
		return errors.ErrUnsupported
	}
	return mygo.Native("apkinstall").Call(ctx, "install", map[string]string{"path": path}, nil)
}
