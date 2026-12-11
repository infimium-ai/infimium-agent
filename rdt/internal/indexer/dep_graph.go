package indexer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var (
	jsImportFromRe = regexp.MustCompile(`(?m)^\s*(?:import|export)\s+(?:[^'"]+\s+from\s+)?['"]([^'"]+)['"]`)
	jsRequireRe    = regexp.MustCompile(`\brequire\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	pyImportRe     = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z0-9_., ]+)`)
	pyFromImportRe = regexp.MustCompile(`(?m)^\s*from\s+(\.+[A-Za-z0-9_.]*|[A-Za-z0-9_.]+)\s+import\b`)
	dartImportRe   = regexp.MustCompile(`(?m)^\s*(?:import|export|part)\s+['"]([^'"]+)['"]`)
	pubspecNameRe  = regexp.MustCompile(`(?m)^name:\s*([^\s#]+)`)

	callRe = regexp.MustCompile(`\b([A-Za-z_$][\w$]*)\s*\(`)

	callKeywords = map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true,
		"function": true, "return": true, "typeof": true, "sizeof": true,
		"new": true, "super": true, "this": true, "class": true,
		"def": true, "fn": true, "match": true, "assert": true,
	}

	resolveExtensions = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".py", ".dart", ".go", ".rs", ".java", ".cs", ".rb", ".php", ".sql"}
	indexFiles        = []string{"index.ts", "index.tsx", "index.js", "index.jsx", "__init__.py", "index.dart", "main.go", "lib.rs"}

	routeCallRe   = regexp.MustCompile(`(?m)\b(app|router|server|fastify)\.(get|post|put|patch|delete|head|options|all|use)\s*\(\s*['"]([^'"]+)['"](?:\s*,\s*([A-Za-z_$][\w$]*))?`)
	routePyDecRe  = regexp.MustCompile(`(?m)@(app|router|blueprint)\.(get|post|put|patch|delete|route)\s*\(\s*['"]([^'"]+)['"]`)
	routeSpringRe = regexp.MustCompile(`(?m)@(Get|Post|Put|Patch|Delete|Request)Mapping\s*\(\s*(?:value\s*=\s*)?['"]([^'"]+)['"]`)
	routeGoRe     = regexp.MustCompile(`(?m)(?:http\.)?HandleFunc\s*\(\s*"([^"]+)"\s*,\s*([A-Za-z_][\w.]*)`)
	routeRustRe   = regexp.MustCompile(`(?m)#\[\s*(get|post|put|patch|delete)\s*\(\s*"([^"]+)"\s*\)\s*\]`)
)

func ExtractImports(filePath string) []string {
	lang := DetectLanguage(filePath)
	if lang != "javascript" && lang != "typescript" && lang != "python" && lang != "dart" {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	return ExtractImportsFromSource(string(raw), lang)
}

func ExtractImportsFromSource(src, lang string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	switch lang {
	case "javascript", "typescript":
		for _, m := range jsImportFromRe.FindAllStringSubmatch(src, -1) {
			add(m[1])
		}
		for _, m := range jsRequireRe.FindAllStringSubmatch(src, -1) {
			add(m[1])
		}
	case "python":
		for _, m := range pyImportRe.FindAllStringSubmatch(src, -1) {
			for _, part := range strings.Split(m[1], ",") {
				name := strings.Fields(strings.TrimSpace(part))
				if len(name) > 0 {
					add(name[0])
				}
			}
		}
		for _, m := range pyFromImportRe.FindAllStringSubmatch(src, -1) {
			add(m[1])
		}
	case "dart":
		for _, m := range dartImportRe.FindAllStringSubmatch(src, -1) {
			add(m[1])
		}
	}
	return out
}

func existingFile(p string) string {
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return ""
	}
	return util.CanonicalizePathCase(p)
}

func resolveCandidates(basePath string) string {
	if hit := existingFile(basePath); hit != "" {
		return hit
	}
	ext := filepath.Ext(basePath)
	withoutExt := strings.TrimSuffix(basePath, ext)
	if ext != "" {
		for _, candExt := range resolveExtensions {
			if hit := existingFile(withoutExt + candExt); hit != "" {
				return hit
			}
		}
	}
	for _, candExt := range resolveExtensions {
		if hit := existingFile(basePath + candExt); hit != "" {
			return hit
		}
	}
	for _, dir := range []string{basePath, withoutExt} {
		for _, idx := range indexFiles {
			if hit := existingFile(filepath.Join(dir, idx)); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func ResolveImport(sourceFile, importPath string, dartPackageRoots map[string]string) string {
	if strings.HasPrefix(importPath, "package:") {
		rest := strings.TrimPrefix(importPath, "package:")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 {
			return ""
		}
		pkg := rest[:slash]
		subpath := rest[slash+1:]
		pkgRoot, ok := dartPackageRoots[pkg]
		if !ok {
			return ""
		}
		return resolveCandidates(filepath.Join(pkgRoot, "lib", subpath))
	}
	if !strings.HasPrefix(importPath, ".") {
		return ""
	}
	base := filepath.Join(filepath.Dir(sourceFile), importPath)
	return resolveCandidates(base)
}

func ReadDartPackageRoots(rootPath string) map[string]string {
	roots := map[string]string{}
	projectPaths := []string{rootPath}

	// Walk up to find infimium.workspace.json if present
	dir := rootPath
	for {
		wsFile := filepath.Join(dir, "infimium.workspace.json")
		if b, err := os.ReadFile(wsFile); err == nil {
			var ws struct {
				Projects []any `json:"projects"`
			}
			if json.Unmarshal(b, &ws) == nil && len(ws.Projects) > 0 {
				var wsPaths []string
				for _, item := range ws.Projects {
					switch v := item.(type) {
					case string:
						wsPaths = append(wsPaths, filepath.Join(dir, v))
					case map[string]any:
						if p, ok := v["path"].(string); ok {
							wsPaths = append(wsPaths, filepath.Join(dir, p))
						}
					}
				}
				if len(wsPaths) > 0 {
					projectPaths = wsPaths
				}
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	for _, p := range projectPaths {
		if b, err := os.ReadFile(filepath.Join(p, "pubspec.yaml")); err == nil {
			if m := pubspecNameRe.FindSubmatch(b); m != nil {
				roots[string(m[1])] = p
			}
		}
	}
	return roots
}

func ExtractSymbolCalls(symbols []model.CodeSymbol) []model.SymbolCall {
	out := []model.SymbolCall{}
	seen := map[string]bool{}
	for _, sym := range symbols {
		if sym.Type == "class" {
			continue
		}
		body := sym.BodyText
		implStart := 0
		switch sym.Language {
		case "python":
			if nl := strings.IndexByte(body, '\n'); nl >= 0 {
				implStart = nl + 1
			}
		case "sql":
			if idx := strings.Index(body, "$$"); idx >= 0 {
				implStart = idx + 2
			}
		default:
			braceIdx := strings.IndexByte(body, '{')
			arrowIdx := strings.Index(body, "=>")
			if braceIdx >= 0 && (arrowIdx < 0 || braceIdx < arrowIdx) {
				implStart = braceIdx + 1
			} else if arrowIdx >= 0 {
				implStart = arrowIdx + 2
			}
		}
		prefix := body[:implStart]
		baseLineOffset := strings.Count(prefix, "\n")
		impl := body[implStart:]
		for _, m := range callRe.FindAllStringSubmatchIndex(impl, -1) {
			callee := impl[m[2]:m[3]]
			if callKeywords[callee] {
				continue
			}
			lineStart := sym.LineStart + baseLineOffset + strings.Count(impl[:m[0]], "\n")
			key := fmt.Sprintf("%s:%s:%d", sym.Name, callee, lineStart)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, model.SymbolCall{
				Caller:    sym.Name,
				Callee:    callee,
				LineStart: lineStart,
			})
		}
	}
	return out
}

func ExtractHTTPRoutes(source, filePath string, symbols []model.CodeSymbol) []model.HTTPRoute {
	offsets := lineOffsets(source)
	enclosing := func(line int) string {
		best := ""
		bestSpan := 1 << 30
		for _, s := range symbols {
			if s.Type != "class" && s.LineStart <= line && s.LineEnd >= line {
				sp := s.LineEnd - s.LineStart
				if sp < bestSpan {
					bestSpan = sp
					best = s.Name
				}
			}
		}
		return best
	}
	nextSymbol := func(line int) string {
		best := ""
		bestLine := 1 << 30
		for _, s := range symbols {
			if s.LineStart >= line && s.LineStart < bestLine {
				bestLine = s.LineStart
				best = s.Name
			}
		}
		return best
	}

	out := []model.HTTPRoute{}

	for _, m := range routeCallRe.FindAllStringSubmatchIndex(source, -1) {
		line := lineAt(offsets, m[0])
		recv := strings.ToLower(source[m[2]:m[3]])
		method := strings.ToUpper(source[m[4]:m[5]])
		routePath := source[m[6]:m[7]]
		handler := ""
		if m[8] >= 0 && m[9] >= 0 {
			handler = source[m[8]:m[9]]
		}
		if handler == "" {
			handler = enclosing(line)
		}
		if handler == "" {
			handler = "anonymous"
		}
		out = append(out, model.HTTPRoute{Method: method, Path: routePath, HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: recv})
	}

	for _, m := range denoServeRe.FindAllStringIndex(source, -1) {
		line := lineAt(offsets, m[0])
		dirName := filepath.Base(filepath.Dir(filePath))
		routePath := "/" + dirName
		framework := "deno"
		if em := edgeFuncPath.FindStringSubmatch(filepath.ToSlash(filePath)); len(em) == 2 {
			dirName = em[1]
			routePath = "/functions/v1/" + dirName
			framework = "supabase-edge"
		}
		handler := enclosing(line)
		if handler == "" {
			handler = "edge:" + dirName
		}
		out = append(out, model.HTTPRoute{Method: "ANY", Path: routePath, HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: framework})
	}

	for _, m := range routePyDecRe.FindAllStringSubmatchIndex(source, -1) {
		line := lineAt(offsets, m[0])
		recv := strings.ToLower(source[m[2]:m[3]])
		method := strings.ToUpper(source[m[4]:m[5]])
		if method == "ROUTE" {
			method = "ANY"
		}
		handler := nextSymbol(line)
		if handler == "" {
			handler = "anonymous"
		}
		out = append(out, model.HTTPRoute{Method: method, Path: source[m[6]:m[7]], HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: recv})
	}

	for _, m := range routeSpringRe.FindAllStringSubmatchIndex(source, -1) {
		line := lineAt(offsets, m[0])
		method := strings.ToUpper(source[m[2]:m[3]])
		if method == "REQUEST" {
			method = "ANY"
		}
		handler := nextSymbol(line)
		if handler == "" {
			handler = "anonymous"
		}
		out = append(out, model.HTTPRoute{Method: method, Path: source[m[4]:m[5]], HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: "spring"})
	}

	for _, m := range routeGoRe.FindAllStringSubmatchIndex(source, -1) {
		line := lineAt(offsets, m[0])
		handler := source[m[4]:m[5]]
		if handler == "" {
			handler = "anonymous"
		}
		out = append(out, model.HTTPRoute{Method: "ANY", Path: source[m[2]:m[3]], HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: "net/http"})
	}

	for _, m := range routeRustRe.FindAllStringSubmatchIndex(source, -1) {
		line := lineAt(offsets, m[0])
		handler := nextSymbol(line)
		if handler == "" {
			handler = "anonymous"
		}
		out = append(out, model.HTTPRoute{Method: strings.ToUpper(source[m[2]:m[3]]), Path: source[m[4]:m[5]], HandlerSymbol: handler, FilePath: filePath, LineStart: line, Framework: "rust-web"})
	}

	return out
}
