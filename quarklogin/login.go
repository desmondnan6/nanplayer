// Package quarklogin connects the Android login window to the drive client.
package quarklogin

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo"

	"github.com/arixbit/xiaomu-mobile/internal/pan"
)

var ErrWindow = errors.New("quark login window did not return a session")

// Login returns only a user-approved session checked against the drive.
// Never replace an existing account just because a web page set a cookie.
func Login(ctx context.Context) (string, error) {
	plugin := mygo.Native("quarklogin")
	var session string
	err := plugin.Call(ctx, "login", nil, &session)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var native *mygo.NativeError
		if errors.As(err, &native) && native.Code == "Unsupported" {
			return "", errors.ErrUnsupported
		}
		if errors.As(err, &native) && native.Code == "Timeout" {
			return "", context.DeadlineExceeded
		}
		return "", ErrWindow
	}
	if session == "" {
		return "", context.Canceled
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := pan.NewQuarkClient(pan.ClientOptions{
		Provider: pan.ProviderQuark, Credentials: &pan.Credentials{QuarkCookie: session},
	})
	if err := client.CheckDriveAccess(check); err != nil {
		return "", err
	}
	return session, nil
}
