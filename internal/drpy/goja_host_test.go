package drpy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// CryptoJS's AES passphrase mode draws its salt from crypto.getRandomValues.
func TestGetRandomValuesFillsTypedArrays(t *testing.T) {
	const entry = "https://example.com/rand.js"
	eng, err := Open(Options{Modules: map[string]string{entry: `export default {
  run() {
    const words = new Uint32Array(16);
    const same = crypto.getRandomValues(words) === words;
    const bytes = new Uint8Array(64);
    crypto.getRandomValues(bytes);
    let nonzero = 0;
    for (const b of bytes) if (b !== 0) nonzero++;
    let wordNonzero = 0;
    for (const w of words) if (w !== 0) wordNonzero++;
    return JSON.stringify({same, nonzero, wordNonzero, blen: bytes.length, wlen: words.length});
  }
};`}})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.Load(entry); err != nil {
		t.Fatal(err)
	}
	got, err := eng.Call(context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"same":true`) || !strings.Contains(got, `"blen":64`) || !strings.Contains(got, `"wlen":16`) {
		t.Fatalf("getRandomValues result %s", got)
	}
	// 64 random bytes all zero has probability 2^-512; treat any nonzero
	// count above a small floor as filled.
	if strings.Contains(got, `"nonzero":0`) || strings.Contains(got, `"wordNonzero":0`) {
		t.Fatalf("getRandomValues left array zeroed: %s", got)
	}
}

// Rule D regression (phase0 item 7): a rule's 一级/搜索 js fragment declares
// `var d` while the engine function already holds a lexical `let d`. goja
// follows the spec and throws "Identifier 'd' has already been declared"
// where QuickJS is lenient; the host scopes eval fragments in an IIFE.
func TestEvalFragmentScopeWrap(t *testing.T) {
	const classic = `
module.exports = {
  category() {
    let d = [];
    let result = null;
    function setResult(v) { result = v; }
    const js = "var d = [{vod_id:'1',vod_name:'甲'}]; setResult(d);";
    eval(js);
    return JSON.stringify({list: result, outer: d.length});
  },
  search() {
    let d = [];
    let result = null;
    function setResult(v) { result = v; }
    eval("let d = [{vod_id:'2'}]; setResult(d);");
    return JSON.stringify({list: result, outer: d.length});
  }
};`
	const esm = `
export default {
  category() {
    let d = [];
    let result = null;
    function setResult(v) { result = v; }
    eval("var d = [{vod_id:'3'}]; setResult(d);");
    return JSON.stringify({list: result, outer: d.length});
  }
};`
	for _, tt := range []struct {
		name, src, method, wantID string
	}{
		{"classic var fragment", classic, "category", `"vod_id":"1"`},
		{"classic let fragment", classic, "search", `"vod_id":"2"`},
		{"esm var fragment", esm, "category", `"vod_id":"3"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const entry = "https://example.com/eval.js"
			eng, err := Open(Options{Modules: map[string]string{entry: tt.src}})
			if err != nil {
				t.Fatal(err)
			}
			defer eng.Close()
			if err := eng.Load(entry); err != nil {
				t.Fatal(err)
			}
			got, err := eng.Call(context.Background(), tt.method)
			if err != nil {
				t.Fatalf("eval fragment failed: %v", err)
			}
			if !strings.Contains(got, tt.wantID) || !strings.Contains(got, `"outer":0`) {
				t.Fatalf("eval fragment result %s", got)
			}
		})
	}
}

func TestWrapEvalCallsRewritesDirectEvalOnly(t *testing.T) {
	src := "function f(){ eval(a); foo.eval(b); const g = eval; eval(c + d); }\n"
	out := wrapEvalCalls(src)
	if strings.Count(out, "__xiaomuWrapEval(") != 2 {
		t.Fatalf("wrapped %q", out)
	}
	if !strings.Contains(out, "foo.eval(b)") || !strings.Contains(out, "const g = eval;") {
		t.Fatalf("non-direct eval touched: %q", out)
	}
	if wrapEvalCalls("export default {};") != "export default {};" {
		t.Fatal("unparsable source must pass through unchanged")
	}
}

// The module loader lowers every import/export form drpy2 files use.
func TestModuleLoaderForms(t *testing.T) {
	const base = "https://example.com/forms/"
	eng, err := Open(Options{Modules: map[string]string{
		base + "lib.js": `
export const named = "named";
export function fn() { return "fn"; }
export class Klass { value() { return "klass"; } }
const secret = "secret";
export { secret as renamed };
export default "default-value";`,
		base + "classic.js": `module.exports = { tag: "classic" };`,
		base + "reexport.js": `export { default } from "./lib.js";
export { named as again } from "./lib.js";`,
		base + "side.js": `globalThis.__sideLoaded = "yes";`,
		base + "entry.js": `
import def, { named, fn, Klass, renamed } from "./lib.js";
import * as ns from "./lib.js";
import classic from "./classic.js";
import reDef, { again } from "./reexport.js";
import "./side.js";
export default {
  run() {
    return [def, named, fn(), new Klass().value(), renamed, ns.named, classic.tag, reDef, again, globalThis.__sideLoaded].join("|");
  }
};`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.Load(base + "entry.js"); err != nil {
		t.Fatal(err)
	}
	got, err := eng.Call(context.Background(), "run")
	want := "default-value|named|fn|klass|secret|named|classic|default-value|named|yes"
	if err != nil || got != want {
		t.Fatalf("run = %q, %v; want %q", got, err, want)
	}
}

// Two engines with different modules and fetchers run side by side without
// sharing state; concurrent calls on one engine serialize safely.
func TestConcurrentEnginesIsolated(t *testing.T) {
	mk := func(title string) *Engine {
		const entry = "https://example.com/iso.js"
		eng, err := Open(Options{
			Modules: map[string]string{entry: fmt.Sprintf(`export default {
  init() { local.set("title", %q); },
  home() { return req("https://example.com/title").content + "|" + local.get("title"); }
};`, title)},
			Fetch: func(_ context.Context, _ Request) (Result, error) {
				return Result{Status: 200, Content: title}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Load(entry); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.Call(context.Background(), "init"); err != nil {
			t.Fatal(err)
		}
		return eng
	}
	a, b := mk("甲"), mk("乙")
	defer a.Close()
	defer b.Close()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		for _, tc := range []struct {
			eng  *Engine
			want string
		}{{a, "甲|甲"}, {b, "乙|乙"}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := tc.eng.Call(context.Background(), "home")
				if err != nil || got != tc.want {
					t.Errorf("home = %q, %v; want %q", got, err, tc.want)
				}
			}()
		}
	}
	wg.Wait()
}

// Options.Timeout caps a call even when the caller's context has no deadline.
func TestOptionsTimeoutInterrupts(t *testing.T) {
	const entry = "https://example.com/timeout.js"
	eng, err := Open(Options{
		Timeout: 50 * time.Millisecond,
		Modules: map[string]string{entry: `export default {busy(){const end=Date.now()+5000;while(Date.now()<end){};return 1},ok(){return 7}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.Load(entry); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = eng.Call(context.Background(), "busy")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout call: %v after %v", err, time.Since(start))
	}
	got, err := eng.Call(context.Background(), "ok")
	if err != nil || got != "7" {
		t.Fatalf("runtime poisoned after timeout: %q %v", got, err)
	}
}

func TestTransformCJKIdentifiers(t *testing.T) {
	src := "import 模板 from\"./模板.js\";import{gbkTool}from\"./gbk.js\";export default 模板;"
	out, isModule := transformModule(src)
	if !isModule {
		t.Fatal("expected module")
	}
	if strings.Contains(out, "import ") || strings.Contains(out, "import{") {
		t.Fatalf("import not lowered: %s", out)
	}
}

func TestDecodeHostEscapes(t *testing.T) {
	got := decodeHostEscapes("https://search.%79%6f%75%6b%75.com/api/search?pg=1")
	want := "https://search.youku.com/api/search?pg=1"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := decodeHostEscapes("https://example.com/a%20b"); got != "https://example.com/a%20b" {
		t.Fatalf("path escapes must stay: %q", got)
	}
}
