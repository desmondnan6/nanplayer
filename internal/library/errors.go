package library

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
)

// Class is the normalized failure category of one source operation
// (docs/source-interface.md §4). The empty class means no failure.
type Class string

const (
	ClassNone        Class = ""
	ClassNetwork     Class = "network"
	ClassParse       Class = "parse"
	ClassUnsupported Class = "unsupported"
	ClassTimeout     Class = "timeout"
	ClassAuth        Class = "auth"
	ClassPlatform    Class = "platform"
)

// Failure is one source operation's normalized failure: the class the UI
// switches on plus the original error for display. It unwraps to Err so
// errors.Is/As keep working through it.
type Failure struct {
	Class Class
	Err   error
}

func (f *Failure) Error() string {
	if f == nil || f.Err == nil {
		return string(f.Class)
	}
	return f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }

// Classify normalizes a source error into one of the six frozen classes
// (docs/source-interface.md §4). Sentinel errors win; unrecognized
// errors fall back to network or parse with the original text kept.
// The platform class never comes from here — it is produced by the
// capability gate (KindFailure), which knows the platform.
func Classify(err error) Class {
	if err == nil {
		return ClassNone
	}
	var failure *Failure
	if errors.As(err, &failure) && failure.Class != ClassNone {
		return failure.Class
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ClassTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ClassTimeout
	}
	var authErr *pan.AuthRequiredError
	if errors.Is(err, jarspider.ErrUntrusted) || errors.Is(err, mediaserver.ErrBadLogin) ||
		errors.Is(err, mediaserver.ErrUnauthorized) ||
		errors.As(err, &authErr) {
		return ClassAuth
	}
	if errors.Is(err, jarspider.ErrInvalidResponse) {
		return ClassParse
	}
	if errors.Is(err, jarspider.ErrUnsupportedSpider) || errors.Is(err, mediaserver.ErrNoPlayableSource) || errors.Is(err, mediaserver.ErrNotVideo) {
		return ClassUnsupported
	}
	var jsonSyntax *json.SyntaxError
	var jsonType *json.UnmarshalTypeError
	var xmlSyntax *xml.SyntaxError
	if errors.As(err, &jsonSyntax) || errors.As(err, &jsonType) || errors.As(err, &xmlSyntax) {
		return ClassParse
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) {
		return ClassNetwork
	}
	return classifyText(err.Error())
}

var httpStatusPattern = regexp.MustCompile(`HTTP \d{3}\b`)

// classifyText covers the string errors the adapters return today
// (fmt.Errorf with an HTTP status, an HTML-instead-of-API notice, a JS
// exception). It is a fallback only; sentinels are matched in Classify.
func classifyText(msg string) Class {
	switch {
	case strings.Contains(msg, "超时"):
		return ClassTimeout
	case strings.Contains(msg, "暂不支持") || strings.Contains(msg, "不支持此站点") ||
		strings.Contains(msg, "不支持此操作"):
		return ClassUnsupported
	case strings.Contains(msg, "请重新登录") || strings.Contains(msg, "登录已失效") ||
		strings.Contains(msg, "需要登录") || strings.Contains(msg, "未登录"):
		return ClassAuth
	case strings.Contains(msg, "返回 HTML") || strings.Contains(msg, "不是 JavaScript") ||
		strings.Contains(msg, "不是 TVBox") || strings.Contains(msg, "返回的是网页") ||
		strings.Contains(msg, "不是 IPTV") || strings.Contains(msg, "SyntaxError") ||
		strings.Contains(msg, "ReferenceError") || strings.Contains(msg, "TypeError"):
		return ClassParse
	case httpStatusPattern.MatchString(msg):
		return ClassNetwork
	default:
		return ClassNetwork
	}
}

// KindFailure is the platform capability gate (docs/source-interface.md
// §3 layer 2): it returns the normalized failure for a site kind this
// platform cannot run, or nil when the kind is runnable. jar (csp) is
// phase 2 on Android and platform-unsupported elsewhere; python and
// unknown kinds are unsupported everywhere. Gated sites must be shown
// with this reason, never silently hidden.
func KindFailure(platform string, kind config.Kind) *Failure {
	switch kind {
	case config.KindCSP:
		if platform == "android" {
			return nil
		}
		if platform == "ios" {
			return &Failure{Class: ClassPlatform, Err: fmt.Errorf("iOS 不支持 jar 源")}
		}
		return &Failure{Class: ClassPlatform, Err: fmt.Errorf("当前平台不支持 jar 源")}
	case config.KindPython:
		return &Failure{Class: ClassUnsupported, Err: fmt.Errorf("暂不支持 Python 源")}
	case config.KindUnknown:
		return &Failure{Class: ClassUnsupported, Err: fmt.Errorf("无法识别的源类型")}
	default:
		return nil
	}
}
