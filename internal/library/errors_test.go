package library

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
)

func TestClassify(t *testing.T) {
	jsonErr := json.Unmarshal([]byte("{"), &struct{}{})
	xmlErr := xml.Unmarshal([]byte("<a><b></a>"), &struct {
		XMLName xml.Name `xml:"a"`
	}{})
	tests := []struct {
		name string
		err  error
		want Class
	}{
		{"nil", nil, ClassNone},
		{"jar response", jarspider.ErrInvalidResponse, ClassParse},
		{"jar dependency", jarspider.ErrUnsupportedSpider, ClassUnsupported},
		{"jar native library", fmt.Errorf("初始化：%w", jarspider.ErrNativeLibrary), ClassUnsupported},
		{"jar network", errors.New("蜘蛛网络请求失败或被策略拒绝"), ClassNetwork},
		{"deadline", context.DeadlineExceeded, ClassTimeout},
		{"canceled", fmt.Errorf("搜索：%w", context.Canceled), ClassTimeout},
		{"bad login", mediaserver.ErrBadLogin, ClassAuth},
		{"unauthorized wrapped", fmt.Errorf("播放：%w", mediaserver.ErrUnauthorized), ClassAuth},
		{"pan auth", &pan.AuthRequiredError{Provider: "example", Reason: "登录已失效"}, ClassAuth},
		{"direct play", mediaserver.ErrNoPlayableSource, ClassUnsupported},
		{"not video", mediaserver.ErrNotVideo, ClassUnsupported},
		{"json syntax", jsonErr, ClassParse},
		{"xml syntax", xmlErr, ClassParse},
		{"url error", &url.Error{Op: "Get", URL: "https://example.com/", Err: errors.New("connection refused")}, ClassNetwork},
		{"http status text", fmt.Errorf("CMS 请求 https://example.com/api: HTTP 404 (Content-Type \"text/html\")"), ClassNetwork},
		{"html instead of api", fmt.Errorf("CMS 请求 https://example.com/api: HTTP 200 返回 HTML (Content-Type \"text/html\")"), ClassParse},
		{"unsupported kind text", fmt.Errorf("暂不支持此站点类型：csp"), ClassUnsupported},
		{"relogin text", fmt.Errorf("百度网盘登录已失效，请重新登录"), ClassAuth},
		{"js exception", fmt.Errorf("SyntaxError: Unexpected token"), ClassParse},
		{"timeout text", fmt.Errorf("请求超时"), ClassTimeout},
		{"unknown falls back to network", errors.New("boom"), ClassNetwork},
		{"failure passthrough", &Failure{Class: ClassPlatform, Err: errors.New("iOS 不支持 jar 源")}, ClassPlatform},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Classify(tt.err); got != tt.want {
				t.Fatalf("Classify(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

func TestKindFailure(t *testing.T) {
	tests := []struct {
		platform string
		kind     config.Kind
		want     Class
	}{
		{"ios", config.KindCSP, ClassPlatform},
		{"android", config.KindCSP, ClassNone},
		{"ios", config.KindPython, ClassUnsupported},
		{"android", config.KindUnknown, ClassUnsupported},
		{"ios", config.KindJSON, ClassNone},
		{"android", config.KindDRPY2, ClassNone},
		{"ios", config.KindXBPQ, ClassNone},
	}
	for _, tt := range tests {
		failure := KindFailure(tt.platform, tt.kind)
		got := ClassNone
		if failure != nil {
			got = failure.Class
		}
		if got != tt.want {
			t.Fatalf("KindFailure(%q, %q) = %q, want %q", tt.platform, tt.kind, got, tt.want)
		}
	}
}

func TestFactoryGate(t *testing.T) {
	ctx := context.Background()
	jar := config.Site{Key: "jar", Name: "示例 jar 源", Kind: config.KindCSP, API: "csp_Example"}
	if _, _, err := OpenSite(ctx, "ios", jar, ""); err == nil {
		t.Fatal("OpenSite ios jar: want error")
	} else {
		var failure *Failure
		if !errors.As(err, &failure) || failure.Class != ClassPlatform {
			t.Fatalf("OpenSite ios jar: err = %v, want platform failure", err)
		}
	}
	// Android passes the gate and reaches the jar bridge, which fails
	// here (no jar configured, no bridge on this platform) — but not
	// with the gate's unsupported failure.
	if _, err := OpenSiteContent(ctx, "android", jar, ""); err == nil {
		t.Fatal("OpenSiteContent android jar: want error")
	} else {
		var failure *Failure
		if errors.As(err, &failure) && failure.Class == ClassUnsupported {
			t.Fatalf("OpenSiteContent android jar: err = %v, want bridge error, not gate failure", err)
		}
	}
	py := config.Site{Key: "py", Kind: config.KindPython, API: "https://example.com/spider.py"}
	if _, _, err := OpenSite(ctx, "android", py, ""); Classify(err) != ClassUnsupported {
		t.Fatalf("OpenSite python: err = %v, want unsupported", err)
	}
}
