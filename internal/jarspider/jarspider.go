// Package jarspider bridges TVBox/CatVod spiders to an isolated Android
// service. NewBridge returns errors.ErrUnsupported on other platforms.
package jarspider

// Bridge runs jar spiders. Create takes a trusted, read-only DEX jar path
// in app-private storage. The apiClass argument is JSON such as
// {"api":"XPath","key":"siteKey"}. The service resolves the simple name
// (without csp_) under com.github.catvod.spider, sets siteKey and passes
// ext unchanged to init(context, ext). The handle identifies this instance.
//
// Call takes JSON arguments and returns the raw method result except for proxy:
//
//	"home"      {"filter": bool}                       -> homeContent
//	"homeVideo" {}                                     -> homeVideoContent
//	"category"  {"tid": string, "pg": string,
//	             "filter": bool, "extend": {string: string}}
//	"detail"    {"ids": [string]}                      -> detailContent
//	"search"    {"key": string, "quick": bool,
//	             "pg": string}                         -> searchContent
//	"player"    {"flag": string, "id": string,
//	             "vipFlags": [string]}                 -> playerContent
//	"live"      {"url": string}                        -> liveContent
//	"proxy"     {"params": {string: string}, "headers": {string: string}}
//
// Proxy requests for proxy://do=... use the same handle and include Range
// when present. The result is JSON with numeric status, string mime,
// string-to-string headers and a standard base64 body (8 MiB decoded max).
//
// Destroy releases the spider and its service connection.
//
//mygo:native
type Bridge interface {
	Create(jarPath, apiClass, ext string) (string, error)
	Call(handle, method, argsJSON string) (string, error)
	Destroy(handle string) error
}
