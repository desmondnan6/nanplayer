package jarspider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
)

// A synchronous native call cannot be interrupted. Keep the slot until
// Destroy returns, even if the caller already left. Match the four
// isolated service components available on older Android versions.
var nativeSlots = make(chan struct{}, 4)

const bridgeTimeout = 30 * time.Second

type request struct {
	ctx          context.Context
	method, args string
	reply        chan result
}

type result struct {
	raw string
	err error
}

// Session owns one worker. Only that worker ever touches the native handle.
type Session struct {
	life  context.Context
	stop  context.CancelFunc
	calls chan request
	flags []string
	home  catalog.Page
}

func start(ctx context.Context, site config.Site, path string, factory func() (Bridge, error)) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, bridgeTimeout)
	defer cancel()
	select {
	case nativeSlots <- struct{}{}:
	case <-ctx.Done():
		releaseJar(path)
		return nil, ctx.Err()
	}
	life, stop := context.WithCancel(context.Background())
	s := &Session{life: life, stop: stop, calls: make(chan request), flags: append([]string{}, site.Flags...)}
	ready := make(chan error, 1)
	go s.run(ctx, site, path, factory, ready)
	select {
	case err := <-ready:
		if err == nil && ctx.Err() == nil {
			return s, nil
		}
		stop()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	case <-ctx.Done():
		stop()
		return nil, ctx.Err()
	case <-life.Done():
		return nil, errors.New("jarspider: 原生桥意外退出")
	}
}

func (s *Session) run(ctx context.Context, site config.Site, path string, factory func() (Bridge, error), ready chan<- error) {
	defer releaseJar(path)
	defer func() {
		// Never log a native panic: it can contain the full call arguments.
		if recover() != nil {
			s.stop()
		}
		<-nativeSlots
	}()
	if ctx.Err() != nil {
		return
	}
	bridge, err := factory()
	if err != nil {
		ready <- errors.New("jarspider: 当前平台没有 jar 桥")
		return
	}
	if ctx.Err() != nil {
		return
	}
	spec, _ := json.Marshal(map[string]string{"api": apiClass(site.API), "key": site.Key})
	handle, err := bridge.Create(path, string(spec), site.Ext)
	if handle != "" {
		defer bridge.Destroy(handle)
	}
	if err != nil || handle == "" {
		ready <- bridgeError("创建蜘蛛", err)
		return
	}
	ready <- nil
	for {
		select {
		case <-s.life.Done():
			return
		case req := <-s.calls:
			if req.ctx.Err() != nil || s.life.Err() != nil {
				continue
			}
			raw, err := bridge.Call(handle, req.method, req.args)
			if err != nil {
				raw, err = "", bridgeError(req.method, err)
			}
			req.reply <- result{raw, err}
		}
	}
}

func (s *Session) call(ctx context.Context, method string, args map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bridgeTimeout)
	defer cancel()
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	req := request{ctx, method, string(raw), make(chan result, 1)}
	select {
	case s.calls <- req:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.life.Done():
		return "", context.Canceled
	}
	select {
	case res := <-req.reply:
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if s.life.Err() != nil {
			return "", context.Canceled
		}
		return res.raw, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.life.Done():
		return "", context.Canceled
	}
}

// Close wakes waiters immediately. Destroy runs after any pending native call.
func (s *Session) Close() { s.stop() }

// Only exact host messages may leave the bridge. Never wrap a platform
// error: it may contain arguments, exception text or a stack trace.
const nativeLibraryFailure = "蜘蛛原生库加载失败"

var ErrInvalidResponse = errors.New("蜘蛛数据无效")
var ErrUnsupportedSpider = errors.New("暂不支持此蜘蛛")
var ErrNativeLibrary = fmt.Errorf("%w：%s", ErrUnsupportedSpider, nativeLibraryFailure)

func bridgeError(method string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if err != nil {
		msg := err.Error()
		switch msg {
		case "蜘蛛调用超时", "蜘蛛隔离服务连接失败或超时":
			return fmt.Errorf("%s：%w", msg, context.DeadlineExceeded)
		case nativeLibraryFailure:
			return ErrNativeLibrary
		case "蜘蛛类或依赖缺失", "蜘蛛 JAR 无效或不支持此 DEX":
			return fmt.Errorf("%w：%s", ErrUnsupportedSpider, msg)
		case "蜘蛛代理响应格式错误", "蜘蛛调用数据过大", "蜘蛛响应过大，代理正文上限 8 MiB", "无效的蜘蛛缓存文件或文件超过 64 MiB":
			return fmt.Errorf("%w：%s", ErrInvalidResponse, msg)
		case "蜘蛛网络请求失败或被策略拒绝", "蜘蛛服务已断开", "蜘蛛隔离服务已断开", "蜘蛛初始化失败", "蜘蛛调用失败":
			return errors.New(msg)
		}
	}
	return fmt.Errorf("jarspider: %s 失败", method)
}
