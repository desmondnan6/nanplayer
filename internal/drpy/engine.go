// Package drpy hosts a drpy2-style JavaScript module on goja.
//
// The engine file (the site's api) is written as an ES module; goja has no
// module support, so modules are lowered by a small source transform (see
// transform.go): imports become require calls, exports become
// module.exports assignments. Imports of assets://js/lib/... resolve to the
// caller's AssetsDir, or to dependencies alongside the selected engine.
// Classic scripts (crypto-js, jsencrypt) run with a CommonJS-style
// module/exports binding. Libraries and site rules are not bundled.
//
// Host globals match the shell drpy2 calls: req, joinUrl, pdfh, pdfa, pd,
// local.get/set/delete, and crypto.getRandomValues.
package drpy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/fileurl"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pdfh"
	"github.com/arixbit/xiaomu-mobile/internal/urljoin"
	"github.com/dop251/goja"
)

// Request is one req() call from JavaScript.
type Request struct {
	URL     string
	Method  string
	Headers map[string]string
	Body    string
}

// Result is the object req() returns.
type Result struct {
	Content string
	Headers map[string]string
	Status  int
}

// Fetcher performs req(). Nil uses HTTP for http(s) URLs.
type Fetcher func(ctx context.Context, req Request) (Result, error)

// Options configures an engine.
type Options struct {
	Fetch     Fetcher
	Modules   map[string]string // module URL -> source, used before the network
	AssetsDir string            // overrides assets:// files; modules.json maps module URLs to local files
	Timeout   time.Duration
}

// Engine serializes runtime access, including Close. Waiting calls are cancellable.
const scriptMemoryLimit = 64 << 20

var scriptSlots = make(chan struct{}, 4)

var errScriptMemory = errors.New("drpy: script memory limit exceeded")

type Engine struct {
	gate           chan struct{}
	vm             *goja.Runtime
	eng            goja.Value
	loaded         bool
	fetch          Fetcher
	useModuleCache bool
	modules        map[string]string
	assets         string
	entry          string
	ctx            context.Context
	store          map[string]string
	timeout        time.Duration
	moduleExports  map[string]goja.Value // resolved module name -> exports object
}

// Open starts a runtime and registers the host globals.
func Open(opt Options) (*Engine, error) {
	modules, err := readModuleOverrides(opt.AssetsDir)
	if err != nil {
		return nil, err
	}
	for name, src := range opt.Modules {
		modules[name] = src
	}
	to := opt.Timeout
	if to <= 0 {
		to = 20 * time.Second
	}
	e := &Engine{
		vm:             goja.New(),
		gate:           make(chan struct{}, 1),
		fetch:          opt.Fetch,
		useModuleCache: opt.Fetch == nil,
		modules:        modules,
		assets:         opt.AssetsDir,
		store:          map[string]string{},
		ctx:            context.Background(),
		timeout:        to,
		moduleExports:  map[string]goja.Value{},
	}
	if e.fetch == nil {
		e.fetch = httpFetch
	}
	if err := e.register(); err != nil {
		return nil, err
	}
	if _, err := e.vm.RunString(prelude); err != nil {
		return nil, fmt.Errorf("drpy: prelude: %w", err)
	}
	return e, nil
}

// Close releases the runtime.
func (e *Engine) Close() error {
	e.gate <- struct{}{}
	defer func() { <-e.gate }()
	e.loaded = false
	e.eng = nil
	e.vm = nil
	e.moduleExports = nil
	return nil
}

// begin owns the runtime until the cancellation observer has joined. The
// observer interrupts the runtime on context cancellation; goja has no
// memory limit, so it also interrupts when the process heap grows past the
// script budget during the call (a best-effort guard, checked again on exit).
func (e *Engine) begin(ctx context.Context) (func(*error), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case e.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.vm == nil {
		<-e.gate
		return nil, fmt.Errorf("drpy: engine closed")
	}
	select {
	case scriptSlots <- struct{}{}:
	case <-ctx.Done():
		<-e.gate
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-scriptSlots
		<-e.gate
		return nil, err
	}
	var cancel context.CancelFunc
	if e.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, e.timeout)
	}
	e.ctx = ctx
	vm := e.vm
	baseline := heapAlloc()
	var memExceeded atomic.Bool
	stop, joined := make(chan struct{}), make(chan struct{})
	var observerErr error
	go func() {
		defer close(joined)
		defer func() {
			if observerErr != nil {
				vm.Interrupt(observerErr)
			}
		}()
		defer logging.Recover("observeScript", &observerErr)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		done := ctx.Done()
		for {
			select {
			case <-stop:
				return
			case <-done:
				vm.Interrupt(ctx.Err())
				return
			case <-tick.C:
				if int64(heapAlloc())-int64(baseline) > scriptMemoryLimit {
					memExceeded.Store(true)
					vm.Interrupt(errScriptMemory)
					return
				}
			}
		}
	}()
	return func(err *error) {
		close(stop)
		<-joined
		vm.ClearInterrupt()
		ctxErr := ctx.Err() // read before cancel() below masks it
		if cancel != nil {
			cancel()
		}
		switch {
		case observerErr != nil:
			*err = observerErr
		case memExceeded.Load():
			*err = errScriptMemory
		case *err == nil && int64(heapAlloc())-int64(baseline) > scriptMemoryLimit:
			*err = errScriptMemory
		case ctxErr != nil:
			*err = ctxErr
		}
		e.ctx = context.Background()
		<-scriptSlots
		<-e.gate
	}, nil
}

func heapAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// Load evaluates the module at moduleURL. Source already in Options.Modules
// is used; otherwise the module loader fetches it.
func (e *Engine) Load(moduleURL string) error {
	return e.LoadContext(context.Background(), moduleURL)
}

// LoadContext cancels both module evaluation and its network requests.
func (e *Engine) LoadContext(ctx context.Context, moduleURL string) (err error) {
	finish, err := e.begin(ctx)
	if err != nil {
		return err
	}
	defer finish(&err)
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.entry = moduleURL
	exports, err := e.requireModule("", moduleURL)
	if err != nil {
		return fmt.Errorf("drpy: load %s: %w", moduleURL, err)
	}
	eng := exports
	if obj := exports.ToObject(e.vm); obj != nil {
		if def := obj.Get("default"); def != nil && !goja.IsUndefined(def) && !goja.IsNull(def) {
			eng = def
		}
	}
	if eng == nil || goja.IsUndefined(eng) || goja.IsNull(eng) {
		return fmt.Errorf("drpy: %s did not export an engine", moduleURL)
	}
	e.eng = eng
	e.loaded = true
	return nil
}

// Call runs a method of the default export and returns its JSON text.
func (e *Engine) Call(ctx context.Context, name string, args ...any) (string, error) {
	return e.call(ctx, name, false, args...)
}

// CallAwait runs a method that returns a Promise. FongMi class spiders may
// implement their methods asynchronously; drpy2's synchronous calls still use Call.
func (e *Engine) CallAwait(ctx context.Context, name string, args ...any) (string, error) {
	return e.call(ctx, name, true, args...)
}

func (e *Engine) call(ctx context.Context, name string, await bool, args ...any) (result string, err error) {
	finish, err := e.begin(ctx)
	if err != nil {
		return "", err
	}
	defer finish(&err)
	if !e.loaded {
		return "", fmt.Errorf("drpy: engine not loaded")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if await {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	fn, ok := goja.AssertFunction(e.eng.ToObject(e.vm).Get(name))
	if !ok {
		return "", fmt.Errorf("drpy: no function %s", name)
	}
	jsArgs := make([]goja.Value, len(args))
	for i, a := range args {
		jsArgs[i] = e.vm.ToValue(a)
	}
	res, err := fn(e.eng, jsArgs...)
	if err != nil {
		return "", err
	}
	if !await {
		return e.stringify(res), nil
	}
	resObj := res.ToObject(e.vm)
	thenFn, ok := goja.AssertFunction(resObj.Get("then"))
	if !ok {
		return "", fmt.Errorf("drpy: %s did not return a Promise", name)
	}
	var settled bool
	var failure error
	onFulfilled := e.vm.ToValue(func(call goja.FunctionCall) goja.Value {
		result = e.stringify(call.Argument(0))
		settled = true
		return goja.Undefined()
	})
	onRejected := e.vm.ToValue(func(call goja.FunctionCall) goja.Value {
		failure = fmt.Errorf("drpy: %s: %s", name, e.jsReason(call.Argument(0)))
		settled = true
		return goja.Undefined()
	})
	if _, err := thenFn(res, onFulfilled, onRejected); err != nil {
		return "", err
	}
	// goja drains queued promise jobs after each script entry; host calls
	// are synchronous, so a promise that has not settled after a few drains
	// never will.
	for i := 0; !settled && i < 10; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if _, err := e.vm.RunString("void 0"); err != nil {
			return "", fmt.Errorf("drpy: %s: %w", name, err)
		}
	}
	if !settled {
		return "", fmt.Errorf("drpy: %s: Promise did not settle", name)
	}
	if failure != nil {
		return "", failure
	}
	return result, nil
}

func (e *Engine) jsReason(v goja.Value) string {
	if v != nil {
		if obj := v.ToObject(e.vm); obj != nil {
			if message := obj.Get("message"); message != nil && !goja.IsUndefined(message) && !goja.IsNull(message) {
				return message.String()
			}
		}
		if !goja.IsUndefined(v) && !goja.IsNull(v) {
			return v.String()
		}
	}
	return "unknown JavaScript rejection"
}

func (e *Engine) stringify(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	if s, ok := v.Export().(string); ok {
		return s
	}
	if jsonObj := e.vm.Get("JSON").ToObject(e.vm); jsonObj != nil {
		if stringifyFn, ok := goja.AssertFunction(jsonObj.Get("stringify")); ok {
			if out, err := stringifyFn(jsonObj, v); err == nil && !goja.IsUndefined(out) {
				return out.String()
			}
		}
	}
	return v.String()
}

func (e *Engine) register() error {
	binds := []struct {
		name string
		fn   func(goja.FunctionCall) goja.Value
	}{
		{"req", e.hostReq},
		{"joinUrl", e.hostJoin},
		{"pdfh", e.hostPDFH},
		{"pdfa", e.hostPDFA},
		{"pd", e.hostPD},
		{"__xiaomuLocalGet", e.hostGet},
		{"__xiaomuLocalSet", e.hostSet},
		{"__xiaomuLocalDel", e.hostDel},
	}
	for _, b := range binds {
		if err := e.vm.Set(b.name, b.fn); err != nil {
			return err
		}
	}
	cryptoObj := e.vm.NewObject()
	if err := cryptoObj.Set("getRandomValues", e.hostGetRandomValues); err != nil {
		return err
	}
	return e.vm.Set("crypto", cryptoObj)
}

const prelude = `
globalThis.console = { log() {}, info() {}, warn() {}, error() {}, debug() {} };
globalThis.print = () => {};
globalThis.local = {
  get(a, b) {
    if (arguments.length >= 2) return __xiaomuLocalGet(String(a ?? ""), String(b ?? ""));
    return __xiaomuLocalGet("", a == null ? "" : String(a));
  },
  set(a, b, c) {
    if (arguments.length >= 3) return __xiaomuLocalSet(String(a ?? ""), String(b ?? ""), c == null ? "" : String(c));
    return __xiaomuLocalSet("", a == null ? "" : String(a), b == null ? "" : String(b));
  },
  delete(a, b) {
    if (arguments.length >= 2) return __xiaomuLocalDel(String(a ?? ""), String(b ?? ""));
    return __xiaomuLocalDel("", a == null ? "" : String(a));
  }
};
// Timers run as promise microtasks when the host drains pending jobs. The
// delay is intentionally ignored; callbacks never enter the runtime from Go threads.
(() => {
  let nextTimer = 1;
  const pending = new Map();
  globalThis.setTimeout = (callback, delay, ...args) => {
    if (typeof callback !== 'function') throw new TypeError('setTimeout callback must be a function');
    const id = nextTimer++;
    pending.set(id, {callback, args});
    Promise.resolve().then(() => {
      const task = pending.get(id);
      if (!task) return;
      pending.delete(id);
      task.callback(...task.args);
    });
    return id;
  };
  globalThis.clearTimeout = id => { pending.delete(Number(id)); };
})();
// __xiaomuDefault is the import interop rule: a module's default export when
// present, otherwise the exports object itself (classic scripts).
globalThis.__xiaomuDefault = function (m) {
  return (m && m.default !== undefined) ? m.default : m;
};
// __xiaomuWrapEval scopes an eval fragment in an IIFE; see wrapEvalCalls.
globalThis.__xiaomuWrapEval = function (code) {
  if (typeof code !== 'string') return code;
  return "(function(){\n" + code + "\n})()";
};
`

func (e *Engine) hostReq(call goja.FunctionCall) goja.Value {
	if len(call.Arguments) < 1 {
		panic(e.vm.NewGoError(fmt.Errorf("req: missing url")))
	}
	raw := argString(call.Argument(0))
	method := http.MethodGet
	headers := map[string]string{}
	body := ""
	if len(call.Arguments) >= 2 {
		if opts, ok := call.Argument(1).Export().(map[string]interface{}); ok {
			if m, ok := opts["method"].(string); ok && m != "" {
				method = strings.ToUpper(m)
			}
			if hm, ok := opts["headers"].(map[string]interface{}); ok {
				for k, v := range hm {
					headers[k] = fmt.Sprint(v)
				}
			}
			switch b := opts["body"].(type) {
			case nil:
			case string:
				body = b
			default:
				buf, err := json.Marshal(b)
				if err != nil {
					panic(e.vm.NewGoError(err))
				}
				body = string(buf)
			}
		}
	}
	res, err := e.fetch(e.ctx, Request{URL: raw, Method: method, Headers: headers, Body: body})
	if err != nil {
		panic(e.vm.NewGoError(err))
	}
	if res.Status >= 400 {
		contentType := headerFold(res.Headers, "Content-Type")
		if strings.Contains(strings.ToLower(contentType), "html") || strings.HasPrefix(strings.TrimSpace(res.Content), "<") {
			panic(e.vm.NewGoError(fmt.Errorf("req %s: HTTP %d (Content-Type %q): 返回 HTML，站点接口可能已失效", raw, res.Status, contentType)))
		}
	}
	if res.Headers == nil {
		res.Headers = map[string]string{}
	}
	return e.vm.ToValue(map[string]any{"content": res.Content, "headers": res.Headers, "code": res.Status})
}

func (e *Engine) hostJoin(call goja.FunctionCall) goja.Value {
	return e.vm.ToValue(urljoin.Join(argStr(call, 0), argStr(call, 1)))
}

func (e *Engine) hostPDFH(call goja.FunctionCall) goja.Value {
	return e.vm.ToValue(pdfh.PDFH(argStr(call, 0), argStr(call, 1)))
}

func (e *Engine) hostPDFA(call goja.FunctionCall) goja.Value {
	got := pdfh.PDFA(argStr(call, 0), argStr(call, 1))
	if got == nil {
		got = []string{}
	}
	return e.vm.ToValue(got)
}

func (e *Engine) hostPD(call goja.FunctionCall) goja.Value {
	return e.vm.ToValue(pdfh.PD(argStr(call, 0), argStr(call, 1), argStr(call, 2)))
}

func (e *Engine) hostGet(call goja.FunctionCall) goja.Value {
	return e.vm.ToValue(e.store[storeKey(argStr(call, 0), argStr(call, 1))])
}

func (e *Engine) hostSet(call goja.FunctionCall) goja.Value {
	k, v := storeKey(argStr(call, 0), argStr(call, 1)), argStr(call, 2)
	e.store[k] = v
	return e.vm.ToValue(v)
}

func (e *Engine) hostDel(call goja.FunctionCall) goja.Value {
	delete(e.store, storeKey(argStr(call, 0), argStr(call, 1)))
	return e.vm.ToValue(true)
}

// hostGetRandomValues fills an integer TypedArray from crypto/rand, the one
// WebCrypto surface CryptoJS's AES passphrase mode needs.
func (e *Engine) hostGetRandomValues(call goja.FunctionCall) goja.Value {
	arg := call.Argument(0)
	obj := arg.ToObject(e.vm)
	if obj == nil {
		panic(e.vm.NewGoError(fmt.Errorf("crypto.getRandomValues: argument must be an integer TypedArray")))
	}
	length := obj.Get("length").ToInteger()
	bpe := obj.Get("BYTES_PER_ELEMENT").ToInteger()
	if length < 0 || bpe <= 0 {
		panic(e.vm.NewGoError(fmt.Errorf("crypto.getRandomValues: argument must be an integer TypedArray")))
	}
	buf := make([]byte, length*bpe)
	if _, err := rand.Read(buf); err != nil {
		panic(e.vm.NewGoError(err))
	}
	for i := int64(0); i < length; i++ {
		var val uint64
		for j := int64(0); j < bpe; j++ {
			val |= uint64(buf[i*bpe+j]) << (8 * uint(j))
		}
		_ = obj.Set(strconv.FormatInt(i, 10), val)
	}
	return arg
}

func storeKey(ns, key string) string { return ns + "\x00" + key }

// requireModule resolves spec against base, loads the source and evaluates
// the module once, returning its exports object.
func (e *Engine) requireModule(base, spec string) (goja.Value, error) {
	name, err := e.normalize(base, spec)
	if err != nil {
		return nil, err
	}
	if exports, ok := e.moduleExports[name]; ok {
		return exports, nil
	}
	src, err := e.loadModuleSource(name)
	if err != nil {
		return nil, err
	}
	return e.evaluateModule(name, src)
}

func (e *Engine) evaluateModule(name, src string) (goja.Value, error) {
	exports := e.vm.NewObject()
	module := e.vm.NewObject()
	if err := module.Set("exports", exports); err != nil {
		return nil, err
	}
	// Cache before evaluating so circular imports see partial exports.
	e.moduleExports[name] = exports
	requireFn := func(call goja.FunctionCall) goja.Value {
		v, err := e.requireModule(name, call.Argument(0).String())
		if err != nil {
			panic(e.vm.NewGoError(err))
		}
		return v
	}
	transformed, esm := transformModule(src)
	var code string
	var args []goja.Value
	if esm {
		// ES modules are strict-mode code; keep that semantics after lowering.
		code = "(function(module, exports, __xiaomuRequire){\"use strict\";\n" + wrapEvalCalls(transformed) + "\n})"
		args = []goja.Value{module, exports, e.vm.ToValue(requireFn)}
	} else {
		code = "(function(module, exports, window, self, global){\n" + wrapEvalCalls(src) + classicFooter(name) + "\n})"
		g := e.vm.GlobalObject()
		args = []goja.Value{module, exports, g, g, g}
	}
	fnVal, err := e.vm.RunString(code)
	if err != nil {
		delete(e.moduleExports, name)
		return nil, err
	}
	fn, ok := goja.AssertFunction(fnVal)
	if !ok {
		delete(e.moduleExports, name)
		return nil, fmt.Errorf("drpy: module %s: wrapper is not a function", name)
	}
	if _, err := fn(goja.Undefined(), args...); err != nil {
		delete(e.moduleExports, name)
		return nil, err
	}
	// Classic scripts may reassign module.exports wholesale.
	final := module.Get("exports")
	e.moduleExports[name] = final
	return final, nil
}

func (e *Engine) normalize(base, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("drpy: empty module specifier")
	}
	if _, ok := e.modules[name]; ok {
		return name, nil
	}
	if strings.HasPrefix(name, "assets://") || strings.Contains(name, "://") {
		return name, nil
	}
	if base == "" || !strings.Contains(base, "://") {
		return name, nil
	}
	bu, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	ru, err := url.Parse(name)
	if err != nil {
		return "", err
	}
	return bu.ResolveReference(ru).String(), nil
}

func (e *Engine) loadModuleSource(name string) (string, error) {
	if src, ok := e.modules[name]; ok {
		return src, nil
	}
	if strings.HasPrefix(name, "assets://") {
		key := strings.TrimPrefix(name, "assets://")
		src, err := e.readAsset(key)
		if err == nil {
			return src, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if strings.HasPrefix(key, "js/lib/") && (strings.HasPrefix(e.entry, "https://") || strings.HasPrefix(e.entry, "http://") || strings.HasPrefix(e.entry, "file://")) {
			src, err = e.loadModuleSource(urljoin.Join(e.entry, strings.TrimPrefix(key, "js/lib/")))
			if err == nil {
				return src, nil
			}
		}
		return "", fmt.Errorf("drpy: 依赖 %s 加载失败，请在脚本目录提供真实的 %s：%w", name, key, err)
	}
	if strings.HasPrefix(name, "file://") {
		p, err := fileurl.Path(name)
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if strings.HasPrefix(name, "http://") || strings.HasPrefix(name, "https://") {
		return e.fetchRemoteModule(name)
	}
	return "", fmt.Errorf("drpy: cannot load module %s", name)
}

// classicFooter publishes the browser globals drpy expects after a classic
// script's UMD wrapper chooses its CommonJS branch.
func classicFooter(name string) string {
	footer := scriptFooter
	u, _ := url.Parse(name)
	if u != nil {
		global := map[string]string{
			"jinja.js": "jinja", "json5.js": "JSON5",
			"pako.min.js": "pako", "pako.js": "pako",
			"jsencrypt.js": "JSEncrypt", "jsencrypt.min.js": "JSEncrypt",
			"node-rsa.js": "NodeRSA",
		}[strings.ToLower(path.Base(u.Path))]
		if global != "" {
			footer += fmt.Sprintf("\nif(module.exports && (typeof module.exports === 'function' || Object.keys(module.exports).length)) globalThis[%q] = module.exports[%q] || module.exports.default || module.exports;\n", global, global)
		}
	}
	return footer
}

const scriptFooter = "\n;try{var __xiaomuOut=module.exports;if(__xiaomuOut&&__xiaomuOut.AES){globalThis.CryptoJS=globalThis.CryptoJS||__xiaomuOut;}}catch(e){}\n"

const (
	remoteModuleTTL        = 15 * time.Minute
	remoteModuleNegTTL     = 5 * time.Minute
	remoteModuleMaxEntries = 128
	remoteModuleMaxBytes   = 4 << 20
)

type remoteModuleStatusError struct {
	status int
	msg    string
}

func (e *remoteModuleStatusError) Error() string { return e.msg }

func isCacheableModuleError(err error) bool {
	var statusErr *remoteModuleStatusError
	return errors.As(err, &statusErr) && (statusErr.status == http.StatusNotFound || statusErr.status == http.StatusGone)
}

type cachedModuleEntry struct {
	content string
	err     error
	expires time.Time
}

type moduleFlight struct {
	done    chan struct{}
	content string
	err     error
}

type remoteModuleCache struct {
	mu       sync.Mutex
	entries  map[string]cachedModuleEntry
	inFlight map[string]*moduleFlight
}

var sharedModuleCache = &remoteModuleCache{}

func (c *remoteModuleCache) putLocked(name string, entry cachedModuleEntry) {
	if c.entries == nil {
		c.entries = map[string]cachedModuleEntry{}
	}
	if _, exists := c.entries[name]; !exists && len(c.entries) >= remoteModuleMaxEntries {
		oldestKey := ""
		var oldestExp time.Time
		for k, v := range c.entries {
			if oldestKey == "" || v.expires.Before(oldestExp) {
				oldestKey, oldestExp = k, v.expires
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[name] = entry
}

func (c *remoteModuleCache) getOrFetch(ctx context.Context, name string, fetch func(context.Context, string) (string, error)) (string, error) {
	now := time.Now()
	c.mu.Lock()
	if entry, ok := c.entries[name]; ok && now.Before(entry.expires) {
		c.mu.Unlock()
		return entry.content, entry.err
	}
	if flight, ok := c.inFlight[name]; ok {
		c.mu.Unlock()
		select {
		case <-flight.done:
			if flight.err == nil || isCacheableModuleError(flight.err) {
				return flight.content, flight.err
			}
			// Fall through and try once independently if the first caller hit a transient error or canceled.
			if ctx != nil && ctx.Err() != nil {
				return "", ctx.Err()
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return fetch(ctx, name)
	}
	flight := &moduleFlight{done: make(chan struct{})}
	if c.inFlight == nil {
		c.inFlight = map[string]*moduleFlight{}
	}
	c.inFlight[name] = flight
	c.mu.Unlock()

	content, err := fetch(ctx, name)

	c.mu.Lock()
	if c.inFlight[name] == flight {
		delete(c.inFlight, name)
	}
	if err == nil && len(content) <= remoteModuleMaxBytes {
		c.putLocked(name, cachedModuleEntry{
			content: content,
			expires: time.Now().Add(remoteModuleTTL),
		})
	} else if isCacheableModuleError(err) {
		c.putLocked(name, cachedModuleEntry{
			err:     err,
			expires: time.Now().Add(remoteModuleNegTTL),
		})
	}
	flight.content, flight.err = content, err
	close(flight.done)
	c.mu.Unlock()
	return content, err
}

// FetchCachedModule downloads and validates a remote JavaScript module through
// the shared in-memory module cache (including in-flight coalescing and 404/410
// negative caching) so callers probing a script before opening a runtime reuse
// the same cached source instead of downloading it twice.
func FetchCachedModule(ctx context.Context, rawURL string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return sharedModuleCache.getOrFetch(ctx, rawURL, func(ctx context.Context, name string) (string, error) {
		return fetchRemoteModuleWith(ctx, httpFetch, name)
	})
}

func (e *Engine) fetchRemoteModule(name string) (string, error) {
	if e.useModuleCache {
		return sharedModuleCache.getOrFetch(e.ctx, name, e.fetchRemoteModuleUncached)
	}
	return e.fetchRemoteModuleUncached(e.ctx, name)
}

func (e *Engine) fetchRemoteModuleUncached(ctx context.Context, name string) (string, error) {
	return fetchRemoteModuleWith(ctx, e.fetch, name)
}

func fetchRemoteModuleWith(ctx context.Context, fetch Fetcher, name string) (string, error) {
	res, err := fetch(ctx, Request{URL: name, Method: http.MethodGet})
	if err != nil {
		return "", fmt.Errorf("drpy: module %s: %w", name, err)
	}
	contentType := headerFold(res.Headers, "Content-Type")
	if res.Status != 0 && (res.Status < 200 || res.Status >= 300) {
		return "", &remoteModuleStatusError{
			status: res.Status,
			msg:    fmt.Sprintf("drpy: module %s: HTTP %d (Content-Type %q)", name, res.Status, contentType),
		}
	}
	// Raw file hosts also serve JavaScript as plain text or binary data.
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch mediaType {
	case "", "text/plain", "application/octet-stream",
		"text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript":
	default:
		if strings.Contains(mediaType, "html") {
			return "", fmt.Errorf("drpy: module %s: HTTP %d: expected JavaScript, got HTML (Content-Type %q)", name, res.Status, contentType)
		}
		return "", fmt.Errorf("drpy: module %s: HTTP %d: expected JavaScript, got Content-Type %q", name, res.Status, contentType)
	}
	if strings.HasPrefix(strings.TrimLeft(res.Content, "\ufeff \t\r\n"), "<") {
		return "", fmt.Errorf("drpy: module %s: HTTP %d: expected JavaScript, got HTML/XML (Content-Type %q)", name, res.Status, contentType)
	}
	return res.Content, nil
}

func (e *Engine) readAsset(key string) (string, error) {
	key = strings.TrimPrefix(key, "/")
	if !filepath.IsLocal(key) {
		return "", fmt.Errorf("drpy: invalid asset path %q", key)
	}
	if e.assets != "" {
		for _, p := range []string{filepath.Join(e.assets, filepath.FromSlash(key)), filepath.Join(e.assets, filepath.Base(key))} {
			if b, err := os.ReadFile(p); err == nil {
				return string(b), nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
	}
	return "", fmt.Errorf("drpy: asset %s: %w", key, os.ErrNotExist)
}

// readModuleOverrides keeps URL-specific replacements in the caller's assets
// directory. Modules retain their original URL so relative imports still work.
func readModuleOverrides(dir string) (map[string]string, error) {
	modules := map[string]string{}
	if dir == "" {
		return modules, nil
	}
	manifest := filepath.Join(dir, "modules.json")
	b, err := os.ReadFile(manifest)
	if os.IsNotExist(err) {
		return modules, nil
	}
	if err != nil {
		return nil, fmt.Errorf("drpy: module overrides %s: %w", manifest, err)
	}
	var files map[string]string
	if err := json.Unmarshal(b, &files); err != nil {
		return nil, fmt.Errorf("drpy: module overrides %s: %w", manifest, err)
	}
	for name, file := range files {
		if !filepath.IsLocal(file) {
			return nil, fmt.Errorf("drpy: module %s: override path %q must be relative to %s", name, file, dir)
		}
		src, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return nil, fmt.Errorf("drpy: module %s: %w", name, err)
		}
		modules[name] = string(src)
	}
	return modules, nil
}

var sharedHTTPClient = sync.OnceValue(func() *http.Client {
	return httpx.NewClient(20 * time.Second)
})

// decodeHostEscapes percent-decodes %XX sequences in the URL authority
// (host) part. Some drpy rules obfuscate host letters as %XX escapes
// (e.g. search.%79%6f%75%6b%75.com); Go's url parser rejects any % in a
// host, while the TVBox/OkHttp stack these rules target accepts them.
func decodeHostEscapes(raw string) string {
	i := strings.Index(raw, "://")
	if i < 0 {
		return raw
	}
	rest := raw[i+3:]
	end := len(rest)
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		end = j
	}
	auth := rest[:end]
	if !strings.Contains(auth, "%") {
		return raw
	}
	var b strings.Builder
	for k := 0; k < len(auth); k++ {
		if auth[k] == '%' && k+2 < len(auth) {
			if v, err := strconv.ParseUint(auth[k+1:k+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				k += 2
				continue
			}
		}
		b.WriteByte(auth[k])
	}
	return raw[:i+3] + b.String() + rest[end:]
}

func httpFetch(ctx context.Context, req Request) (Result, error) {
	if req.Method == "" {
		req.Method = http.MethodGet
	}
	var body io.Reader
	if req.Body != "" {
		body = strings.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, decodeHostEscapes(req.URL), body)
	if err != nil {
		return Result{}, err
	}
	httpReq.Header.Set("User-Agent", "xiaomu/0.0.1")
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := sharedHTTPClient().Do(httpReq)
	if err != nil {
		return Result{}, err
	}
	defer httpx.DrainAndClose(resp.Body)
	buf, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 16<<20)
	if err != nil {
		return Result{}, err
	}
	h := map[string]string{}
	for k, v := range resp.Header {
		if len(v) > 0 {
			h[k] = strings.Join(v, ", ")
		}
	}
	return Result{Content: string(buf), Headers: h, Status: resp.StatusCode}, nil
}

func headerFold(headers map[string]string, name string) string {
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func argStr(call goja.FunctionCall, i int) string { return argString(call.Argument(i)) }

func argString(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	return v.String()
}
