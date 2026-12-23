package drpy

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
)

// goja has no ES module support, so modules are lowered with a small source
// transform before evaluation: import statements become __xiaomuRequire
// calls, export statements become module.exports assignments. The transform
// is regex-based and assumes drpy2-style files (imports/exports at statement
// level, not inside strings or comments). Files without any import/export
// are classic scripts and run with a CommonJS-style module/exports binding
// instead (see evaluateModule).

var (
	reImportDefaultNamed = regexp.MustCompile(`import\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*,\s*\{([^}]*)\}\s*from\s*["']([^"']+)["']\s*;?`)
	reImportDefaultNS    = regexp.MustCompile(`import\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*,\s*\*\s*as\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*from\s*["']([^"']+)["']\s*;?`)
	reImportNS           = regexp.MustCompile(`import\s*\*\s*as\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*from\s*["']([^"']+)["']\s*;?`)
	reImportNamed        = regexp.MustCompile(`import\s*\{([^}]*)\}\s*from\s*["']([^"']+)["']\s*;?`)
	reImportDefault      = regexp.MustCompile(`import\s+([\p{L}_$][\p{L}\p{N}_$]*)\s*from\s*["']([^"']+)["']\s*;?`)
	reImportSide         = regexp.MustCompile(`import\s*["']([^"']+)["']\s*;?`)
	reExportStar         = regexp.MustCompile(`export\s*\*\s*from\s*["']([^"']+)["']\s*;?`)
	reExportFrom         = regexp.MustCompile(`export\s*\{([^}]*)\}\s*from\s*["']([^"']+)["']\s*;?`)
	reExportList         = regexp.MustCompile(`export\s*\{([^}]*)\}\s*;?`)
	reExportDefault      = regexp.MustCompile(`export\s+default\b\s*`)
	reExportDecl         = regexp.MustCompile(`export\s+(?:async\s+function|function|class|const|let|var)\s+([\p{L}_$][\p{L}\p{N}_$]*)`)
)

// transformModule lowers ES module syntax in src. The second result reports
// whether any import/export was found (false means classic script).
func transformModule(src string) (string, bool) {
	changed := 0
	temp := 0
	nextTemp := func() string {
		name := fmt.Sprintf("__xiaomuMod%d", temp)
		temp++
		return name
	}
	quote := func(spec string) string {
		b, _ := json.Marshal(spec)
		return string(b)
	}
	replace := func(re *regexp.Regexp, fn func(m []string) string) {
		src = re.ReplaceAllStringFunc(src, func(match string) string {
			changed++
			return fn(re.FindStringSubmatch(match))
		})
	}

	replace(reImportDefaultNamed, func(m []string) string {
		t := nextTemp()
		return fmt.Sprintf("const %s = __xiaomuRequire(%s); const %s = __xiaomuDefault(%s); const {%s} = %s;",
			t, quote(m[3]), m[1], t, destructureList(m[2]), t)
	})
	replace(reImportDefaultNS, func(m []string) string {
		t := nextTemp()
		return fmt.Sprintf("const %s = __xiaomuRequire(%s); const %s = __xiaomuDefault(%s); const %s = %s;",
			t, quote(m[3]), m[1], t, m[2], t)
	})
	replace(reImportNS, func(m []string) string {
		return fmt.Sprintf("const %s = __xiaomuRequire(%s);", m[1], quote(m[2]))
	})
	replace(reImportNamed, func(m []string) string {
		return fmt.Sprintf("const {%s} = __xiaomuRequire(%s);", destructureList(m[1]), quote(m[2]))
	})
	replace(reImportDefault, func(m []string) string {
		return fmt.Sprintf("const %s = __xiaomuDefault(__xiaomuRequire(%s));", m[1], quote(m[2]))
	})
	replace(reImportSide, func(m []string) string {
		return fmt.Sprintf("__xiaomuRequire(%s);", quote(m[1]))
	})

	replace(reExportStar, func(m []string) string {
		return fmt.Sprintf("Object.assign(module.exports, __xiaomuRequire(%s));", quote(m[1]))
	})
	replace(reExportFrom, func(m []string) string {
		t := nextTemp()
		var b strings.Builder
		fmt.Fprintf(&b, "const %s = __xiaomuRequire(%s);", t, quote(m[2]))
		for _, spec := range splitSpecifiers(m[1]) {
			name, alias := spec[0], spec[1]
			switch {
			case name == "default":
				fmt.Fprintf(&b, " module.exports.%s = __xiaomuDefault(%s);", alias, t)
			default:
				fmt.Fprintf(&b, " module.exports.%s = %s.%s;", alias, t, name)
			}
		}
		return b.String()
	})
	replace(reExportList, func(m []string) string {
		var b strings.Builder
		for _, spec := range splitSpecifiers(m[1]) {
			fmt.Fprintf(&b, "module.exports.%s = %s;", spec[1], spec[0])
		}
		return b.String()
	})
	replace(reExportDefault, func(m []string) string {
		return "module.exports.default = "
	})

	var decls []string
	src = reExportDecl.ReplaceAllStringFunc(src, func(match string) string {
		changed++
		m := reExportDecl.FindStringSubmatch(match)
		decls = append(decls, m[1])
		// Strip the leading "export" keyword, keep the declaration.
		return strings.TrimSpace(strings.TrimPrefix(match, "export"))
	})
	for _, name := range decls {
		src += fmt.Sprintf("\nmodule.exports.%s = %s;", name, name)
	}
	return src, changed > 0
}

// splitSpecifiers parses "a, b as c" into [name, alias] pairs (alias
// defaults to name).
func splitSpecifiers(list string) [][2]string {
	var out [][2]string
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, alias, found := strings.Cut(part, " as ")
		name = strings.TrimSpace(name)
		alias = strings.TrimSpace(alias)
		if !found || alias == "" {
			alias = name
		}
		out = append(out, [2]string{name, alias})
	}
	return out
}

// destructureList renders an import specifier list as object destructuring.
func destructureList(list string) string {
	specs := splitSpecifiers(list)
	parts := make([]string, len(specs))
	for i, spec := range specs {
		if spec[0] == spec[1] {
			parts[i] = spec[0]
		} else {
			parts[i] = spec[0] + ": " + spec[1]
		}
	}
	return strings.Join(parts, ", ")
}

// wrapEvalCalls rewrites direct eval(x) calls to eval(__xiaomuWrapEval(x)).
// __xiaomuWrapEval wraps the fragment in an IIFE so declarations inside rule
// fragments (一级/搜索 js) cannot collide with the engine function's own
// lexical bindings — goja follows the spec and throws
// "Identifier 'd' has already been declared" where QuickJS is lenient.
// Assignments to outer variables and calls to outer helpers still resolve
// through the scope chain; only the eval completion value is lost (rule
// fragments report through setResult-style helpers, not completion values).
// If the source does not parse, it is returned unchanged.
func wrapEvalCalls(src string) (out string) {
	defer func() {
		if recover() != nil {
			out = src
		}
	}()
	prog, err := parser.ParseFile(nil, "", src, 0)
	if err != nil {
		return src
	}
	type span struct{ start, end int }
	var spans []span
	walkAST(prog, func(n ast.Node) {
		ce, ok := n.(*ast.CallExpression)
		if !ok || len(ce.ArgumentList) == 0 {
			return
		}
		if id, ok := ce.Callee.(*ast.Identifier); ok && id.Name == "eval" {
			arg := ce.ArgumentList[0]
			spans = append(spans, span{int(arg.Idx0()) - 1, int(arg.Idx1()) - 1})
		}
	})
	if len(spans) == 0 {
		return src
	}
	// Apply back-to-front; an edit nested inside another shifts the outer
	// span's end by the inserted length.
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	const open, close_ = "__xiaomuWrapEval(", ")"
	applied := make([]span, 0, len(spans)) // original-coordinate spans already edited
	for _, sp := range spans {
		shift := 0
		for _, done := range applied {
			if done.start > sp.start && done.start < sp.end {
				shift += len(open) + len(close_)
			}
		}
		end := sp.end + shift
		src = src[:sp.start] + open + src[sp.start:end] + close_ + src[end:]
		applied = append(applied, sp)
	}
	return src
}

func walkAST(n ast.Node, fn func(ast.Node)) {
	if n == nil {
		return
	}
	fn(n)
	v := reflect.ValueOf(n)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if !f.CanInterface() {
			continue
		}
		switch f.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !f.IsNil() {
				if child, ok := f.Interface().(ast.Node); ok {
					walkAST(child, fn)
				}
			}
		case reflect.Slice:
			for j := 0; j < f.Len(); j++ {
				el := f.Index(j)
				if el.CanInterface() {
					if child, ok := el.Interface().(ast.Node); ok {
						walkAST(child, fn)
					}
				}
			}
		}
	}
}
