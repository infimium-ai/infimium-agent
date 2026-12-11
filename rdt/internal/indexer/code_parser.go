package indexer

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

// CodeParser parses multi-language source files into CodeSymbol declarations.
type CodeParser struct{}

func NewCodeParser() *CodeParser { return &CodeParser{} }

func DetectLanguage(filePath string) string {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".py":
		return "python"
	case ".dart":
		return "dart"
	case ".sql":
		return "sql"
	case ".go":
		return "go"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".cs":
		return "csharp"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	default:
		return ""
	}
}

func (p *CodeParser) ParseFile(filePath string) []model.CodeSymbol {
	lang := DetectLanguage(filePath)
	if lang == "" {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	return p.ParseSource(filePath, string(raw), lang)
}

func (p *CodeParser) ParseSource(filePath, source, lang string) []model.CodeSymbol {
	switch lang {
	case "javascript", "typescript":
		return parseJSTS(filePath, source, lang)
	case "dart":
		return parseDart(filePath, source)
	case "python":
		return parsePython(filePath, source)
	case "sql":
		return parseSQLSymbols(filePath, source)
	case "go":
		return parseGo(filePath, source)
	case "rust":
		return parseRust(filePath, source)
	case "java", "csharp":
		return parseJavaLike(filePath, source, lang)
	case "ruby":
		return parseRuby(filePath, source)
	case "php":
		return parsePHP(filePath, source)
	default:
		return nil
	}
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func lineOffsets(src string) []int {
	offsets := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	return offsets
}

func lineAt(offsets []int, pos int) int {
	lo, hi := 0, len(offsets)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		if offsets[mid] <= pos {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return hi + 1
}

// findMatchingBrace finds the closing '}' matching the '{' at openIdx, skipping strings and comments.
func findMatchingBrace(src string, openIdx int) int {
	if openIdx < 0 || openIdx >= len(src) || src[openIdx] != '{' {
		return -1
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		c := src[i]
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		if c == '\'' || c == '"' || c == '`' {
			quote := c
			if quote != '`' && i+2 < len(src) && src[i+1] == quote && src[i+2] == quote {
				// Triple quoted string (Dart/Python)
				i += 3
				for i+2 < len(src) && !(src[i] == quote && src[i+1] == quote && src[i+2] == quote) {
					if src[i] == '\\' {
						i++
					}
					i++
				}
				i += 2
				continue
			}
			i++
			for i < len(src) && src[i] != quote {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(src) - 1
}

// findStatementEnd finds the next ';' outside parens/strings/comments.
func findStatementEnd(src string, start int) int {
	paren := 0
	bracket := 0
	brace := 0
	for i := start; i < len(src); i++ {
		c := src[i]
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < len(src) && src[i] != q {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			continue
		}
		switch c {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ';':
			if paren == 0 && bracket == 0 && brace == 0 {
				return i
			}
		}
	}
	return len(src) - 1
}

var (
	jsClassRe    = regexp.MustCompile(`(?m)^[ \t]*(?:export\s+(?:default\s+)?)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)[^{]*\{`)
	jsFuncRe     = regexp.MustCompile(`(?m)^[ \t]*(?:export\s+(?:default\s+)?)?(?:async\s+)?function\s*\*?\s+([A-Za-z_$][\w$]*)\s*(?:<[^>{]*>)?\s*\([^)]*\)(?:\s*:\s*[^{]+)?\s*\{`)
	jsArrowRe    = regexp.MustCompile(`(?m)^[ \t]*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=>\s*`)
	jsMethodRe   = regexp.MustCompile(`(?m)^[ \t]+(?:(?:public|private|protected|static|readonly|override|async|get|set)\s+)*([A-Za-z_$#][\w$]*)\s*(?:<[^>{]*>)?\s*\([^)]*\)(?:\s*:\s*[^{]+)?\s*\{`)
	denoServeRe  = regexp.MustCompile(`(?m)\b(?:Deno\.)?serve\s*\(`)
	edgeFuncPath = regexp.MustCompile(`/functions/([^/]+)/[^/]+$`)

	jsReservedMethodNames = map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true, "with": true, "return": true, "function": true, "class": true,
	}
)

func parseJSTS(filePath, src, lang string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	seen := map[string]bool{}
	add := func(sym model.CodeSymbol) {
		key := sym.Name + "@" + string(rune(sym.LineStart)) + ":" + sym.Type
		if !seen[key] {
			seen[key] = true
			out = append(out, sym)
		}
	}

	// Track class ranges so we only extract methods inside classes
	type span struct{ start, end int }
	var classSpans []span
	for _, m := range jsClassRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		openBrace := strings.LastIndex(src[m[0]:m[1]], "{") + m[0]
		endBrace := findMatchingBrace(src, openBrace)
		if endBrace < openBrace {
			continue
		}
		startPos := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		body := src[startPos : endBrace+1]
		sig := strings.TrimSpace(strings.TrimSuffix(collapseWS(src[startPos:openBrace]), "{"))
		classSpans = append(classSpans, span{openBrace + 1, endBrace})
		add(model.CodeSymbol{
			Name:          name,
			Type:          "class",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, startPos),
			LineEnd:       lineAt(offsets, endBrace),
			Language:      lang,
			BodyText:      body,
			SignatureText: sig,
		})
	}

	// Functions
	for _, m := range jsFuncRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		openBrace := strings.LastIndex(src[m[0]:m[1]], "{") + m[0]
		endBrace := findMatchingBrace(src, openBrace)
		if endBrace < openBrace {
			continue
		}
		startPos := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		body := src[startPos : endBrace+1]
		sig := strings.TrimSpace(collapseWS(src[startPos:openBrace]))
		add(model.CodeSymbol{
			Name:          name,
			Type:          "function",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, startPos),
			LineEnd:       lineAt(offsets, endBrace),
			Language:      lang,
			BodyText:      body,
			SignatureText: sig,
		})
	}

	// Arrow functions
	for _, m := range jsArrowRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		startPos := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		afterArrow := m[1]
		var endPos int
		if afterArrow < len(src) && src[afterArrow] == '{' {
			endPos = findMatchingBrace(src, afterArrow)
		} else {
			endPos = findStatementEnd(src, afterArrow)
		}
		if endPos < startPos {
			continue
		}
		body := src[startPos : endPos+1]
		sig := strings.TrimSpace(collapseWS(src[startPos:afterArrow]))
		add(model.CodeSymbol{
			Name:          name,
			Type:          "arrow_function",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, startPos),
			LineEnd:       lineAt(offsets, endPos),
			Language:      lang,
			BodyText:      body,
			SignatureText: sig,
		})
	}

	// Class methods
	for _, cs := range classSpans {
		sub := src[cs.start:cs.end]
		for _, m := range jsMethodRe.FindAllStringSubmatchIndex(sub, -1) {
			name := sub[m[2]:m[3]]
			if jsReservedMethodNames[name] {
				continue
			}
			absStart := cs.start + m[0]
			absEndHeader := cs.start + m[1]
			openBrace := strings.LastIndex(src[absStart:absEndHeader], "{") + absStart
			// Check brace depth inside class body (only top-level class members)
			if braceDepthBetween(src, cs.start, absStart) != 0 {
				continue
			}
			endBrace := findMatchingBrace(src, openBrace)
			if endBrace < openBrace || endBrace > cs.end {
				continue
			}
			startPos := absStart + len(src[absStart:absEndHeader]) - len(strings.TrimLeft(src[absStart:absEndHeader], " \t"))
			body := src[startPos : endBrace+1]
			sig := strings.TrimSpace(collapseWS(src[startPos:openBrace]))
			add(model.CodeSymbol{
				Name:          name,
				Type:          "method",
				FilePath:      filePath,
				LineStart:     lineAt(offsets, startPos),
				LineEnd:       lineAt(offsets, endBrace),
				Language:      lang,
				BodyText:      body,
				SignatureText: sig,
			})
		}
	}

	// Deno.serve / serve edge function
	for _, m := range denoServeRe.FindAllStringIndex(src, -1) {
		openParen := strings.Index(src[m[0]:], "(") + m[0]
		endParen := findMatchingParen(src, openParen)
		if endParen < openParen {
			endParen = len(src) - 1
		}
		dirName := filepath.Base(filepath.Dir(filePath))
		if em := edgeFuncPath.FindStringSubmatch(filepath.ToSlash(filePath)); len(em) == 2 {
			dirName = em[1]
		}
		body := src[m[0] : endParen+1]
		add(model.CodeSymbol{
			Name:          "edge:" + dirName,
			Type:          "function",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, m[0]),
			LineEnd:       lineAt(offsets, endParen),
			Language:      lang,
			BodyText:      body,
			SignatureText: collapseWS(src[m[0]:min(endParen+1, m[0]+120)]),
		})
	}
	return out
}

func findMatchingParen(src string, openIdx int) int {
	if openIdx < 0 || openIdx >= len(src) || src[openIdx] != '(' {
		return -1
	}
	depth := 0
	for i := openIdx; i < len(src); i++ {
		c := src[i]
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < len(src) && src[i] != q {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(src) - 1
}

func braceDepthBetween(src string, start, end int) int {
	depth := 0
	for i := start; i < end && i < len(src); i++ {
		c := src[i]
		if c == '/' && i+1 < end {
			if src[i+1] == '/' {
				for i < end && src[i] != '\n' {
					i++
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < end && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < end && src[i] != q {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
		}
	}
	return depth
}

var (
	dartClassRe  = regexp.MustCompile(`(?m)^[ \t]*(?:(?:abstract|base|final|interface|sealed|mixin)\s+)*(?:class|mixin|extension)\s+([A-Za-z_][\w]*)[^{]*\{`)
	dartTopFnRe  = regexp.MustCompile(`(?m)^(?:[A-Za-z_][\w<>, ?\.]+\s+)?([A-Za-z_][\w]*)\s*(?:<[^>{]*>)?\s*\([^)]*\)\s*(?:async\s*\*?\s*|sync\s*\*\s*)?(?:\{|=>)`)
	dartMethodRe = regexp.MustCompile(`(?m)^[ \t]+(?:(?:static|external|factory|const|covariant|late)\s+)*(?:(?:[A-Za-z_][\w<>, ?\.\[\]]+\s+)?(?:(get|set)\s+)?([A-Za-z_][\w]*))\s*(?:<[^>{]*>)?(?:\([^)]*\))?\s*(?:async\s*\*?\s*|sync\s*\*\s*)?(?:\{|=>)`)
	dartKeywords = map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true,
		"class": true, "mixin": true, "extension": true, "enum": true, "typedef": true,
		"else": true, "try": true, "finally": true, "do": true, "case": true, "default": true,
		"assert": true, "super": true, "this": true, "new": true, "await": true, "throw": true,
	}
)

func parseDart(filePath, src string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	type span struct{ start, end int }
	var classSpans []span

	for _, m := range dartClassRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		openBrace := strings.LastIndex(src[m[0]:m[1]], "{") + m[0]
		endBrace := findMatchingBrace(src, openBrace)
		if endBrace < openBrace {
			continue
		}
		startPos := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		body := src[startPos : endBrace+1]
		sig := strings.TrimSpace(collapseWS(src[startPos:openBrace]))
		classSpans = append(classSpans, span{openBrace + 1, endBrace})
		out = append(out, model.CodeSymbol{
			Name:          name,
			Type:          "class",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, startPos),
			LineEnd:       lineAt(offsets, endBrace),
			Language:      "dart",
			BodyText:      body,
			SignatureText: sig,
		})
	}

	inClass := func(pos int) bool {
		for _, cs := range classSpans {
			if pos >= cs.start && pos <= cs.end {
				return true
			}
		}
		return false
	}

	// Top-level functions
	for _, m := range dartTopFnRe.FindAllStringSubmatchIndex(src, -1) {
		if inClass(m[0]) || braceDepthBetween(src, 0, m[0]) != 0 {
			continue
		}
		name := src[m[2]:m[3]]
		if dartKeywords[name] {
			continue
		}
		startPos := m[0]
		headerEnd := m[1]
		var endPos int
		var sigEnd int
		if strings.HasSuffix(src[startPos:headerEnd], "{") {
			sigEnd = headerEnd - 1
			endPos = findMatchingBrace(src, sigEnd)
		} else {
			sigEnd = headerEnd - 2
			endPos = findStatementEnd(src, headerEnd)
		}
		if endPos < startPos {
			continue
		}
		out = append(out, model.CodeSymbol{
			Name:          name,
			Type:          "function",
			FilePath:      filePath,
			LineStart:     lineAt(offsets, startPos),
			LineEnd:       lineAt(offsets, endPos),
			Language:      "dart",
			BodyText:      src[startPos : endPos+1],
			SignatureText: strings.TrimSpace(collapseWS(src[startPos:sigEnd])),
		})
	}

	// Class methods & getters/setters
	for _, cs := range classSpans {
		sub := src[cs.start:cs.end]
		for _, m := range dartMethodRe.FindAllStringSubmatchIndex(sub, -1) {
			absStart := cs.start + m[0]
			absEnd := cs.start + m[1]
			if braceDepthBetween(src, cs.start, absStart) != 0 {
				continue
			}
			getSet := ""
			if m[2] >= 0 && m[3] >= 0 {
				getSet = sub[m[2]:m[3]]
			}
			name := sub[m[4]:m[5]]
			if dartKeywords[name] {
				continue
			}
			header := src[absStart:absEnd]
			// Must either be get/set or have '('
			if getSet == "" && !strings.Contains(header, "(") {
				continue
			}
			startPos := absStart + len(header) - len(strings.TrimLeft(header, " \t"))
			var endPos int
			var sigEnd int
			if strings.HasSuffix(header, "{") {
				sigEnd = absEnd - 1
				endPos = findMatchingBrace(src, sigEnd)
			} else {
				sigEnd = absEnd - 2
				endPos = findStatementEnd(src, absEnd)
			}
			if endPos < startPos || endPos > cs.end {
				continue
			}
			out = append(out, model.CodeSymbol{
				Name:          name,
				Type:          "method",
				FilePath:      filePath,
				LineStart:     lineAt(offsets, startPos),
				LineEnd:       lineAt(offsets, endPos),
				Language:      "dart",
				BodyText:      src[startPos : endPos+1],
				SignatureText: strings.TrimSpace(collapseWS(src[startPos:sigEnd])),
			})
		}
	}
	return out
}

var (
	pyDefRe = regexp.MustCompile(`^([ \t]*)(?:async\s+)?(def|class)\s+([A-Za-z_][\w]*)\b`)
)

func parsePython(filePath, src string) []model.CodeSymbol {
	lines := strings.Split(src, "\n")
	var out []model.CodeSymbol
	for i, line := range lines {
		m := pyDefRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := len(strings.ReplaceAll(m[1], "\t", "    "))
		kind := "function"
		if m[2] == "class" {
			kind = "class"
		} else if indent > 0 {
			kind = "method"
		}
		name := m[3]
		endLine := i
		for j := i + 1; j < len(lines); j++ {
			trimmed := strings.TrimSpace(lines[j])
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			curIndent := len(strings.ReplaceAll(leadingIndentRe.FindString(lines[j]), "\t", "    "))
			if curIndent <= indent {
				break
			}
			endLine = j
		}
		body := strings.Join(lines[i:endLine+1], "\n")
		out = append(out, model.CodeSymbol{
			Name:          name,
			Type:          kind,
			FilePath:      filePath,
			LineStart:     i + 1,
			LineEnd:       endLine + 1,
			Language:      "python",
			BodyText:      strings.TrimLeft(body, " \t"),
			SignatureText: strings.TrimSpace(line),
		})
	}
	return out
}

var (
	sqlFuncRe    = regexp.MustCompile(`(?is)\bCREATE\s+(?:OR\s+REPLACE\s+)?(?:FUNCTION|PROCEDURE)\s+(?:[A-Za-z_][\w]*\.)?"?([A-Za-z_][\w]*)"?`)
	sqlTableRe   = regexp.MustCompile(`(?is)\bCREATE\s+(?:TEMP(?:ORARY)?\s+|UNLOGGED\s+|MATERIALIZED\s+)?(?:TABLE|VIEW)\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:[A-Za-z_][\w]*\.)?"?([A-Za-z_][\w]*)"?`)
	sqlPolicyRe  = regexp.MustCompile(`(?is)\bCREATE\s+POLICY\s+"?([^"\s]+)"?`)
	sqlTriggerRe = regexp.MustCompile(`(?is)\bCREATE\s+(?:OR\s+REPLACE\s+)?TRIGGER\s+"?([A-Za-z_][\w]*)"?`)
	sqlIndexRe   = regexp.MustCompile(`(?is)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?"?([A-Za-z_][\w]*)"?`)
)

func parseSQLSymbols(filePath, src string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	// Split statements respecting $$ dollar quotes
	stmts := splitSQLStatements(src)
	for _, st := range stmts {
		body := strings.TrimSpace(src[st.start:st.end])
		if body == "" {
			continue
		}
		ls := lineAt(offsets, st.start)
		le := lineAt(offsets, st.end-1)
		sig := collapseWS(strings.Split(body, "\n")[0])
		if m := sqlFuncRe.FindStringSubmatch(body); m != nil {
			out = append(out, model.CodeSymbol{Name: m[1], Type: "function", FilePath: filePath, LineStart: ls, LineEnd: le, Language: "sql", BodyText: body, SignatureText: sig})
		} else if m := sqlTableRe.FindStringSubmatch(body); m != nil {
			out = append(out, model.CodeSymbol{Name: m[1], Type: "class", FilePath: filePath, LineStart: ls, LineEnd: le, Language: "sql", BodyText: body, SignatureText: sig})
		} else if m := sqlPolicyRe.FindStringSubmatch(body); m != nil {
			out = append(out, model.CodeSymbol{Name: m[1], Type: "function", FilePath: filePath, LineStart: ls, LineEnd: le, Language: "sql", BodyText: body, SignatureText: sig})
		} else if m := sqlTriggerRe.FindStringSubmatch(body); m != nil {
			out = append(out, model.CodeSymbol{Name: m[1], Type: "function", FilePath: filePath, LineStart: ls, LineEnd: le, Language: "sql", BodyText: body, SignatureText: sig})
		} else if m := sqlIndexRe.FindStringSubmatch(body); m != nil {
			out = append(out, model.CodeSymbol{Name: m[1], Type: "method", FilePath: filePath, LineStart: ls, LineEnd: le, Language: "sql", BodyText: body, SignatureText: sig})
		}
	}
	return out
}

type sqlSpan struct{ start, end int }

func splitSQLStatements(src string) []sqlSpan {
	var spans []sqlSpan
	start := 0
	inDollar := false
	inSingle := false
	for i := 0; i < len(src); i++ {
		if !inSingle && !inDollar && i+1 < len(src) && src[i] == '-' && src[i+1] == '-' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if !inDollar && src[i] == '\'' {
			inSingle = !inSingle
			continue
		}
		if !inSingle && i+1 < len(src) && src[i] == '$' && src[i+1] == '$' {
			inDollar = !inDollar
			i++
			continue
		}
		if !inSingle && !inDollar && src[i] == ';' {
			spans = append(spans, sqlSpan{start, i + 1})
			start = i + 1
		}
	}
	if start < len(src) && strings.TrimSpace(src[start:]) != "" {
		spans = append(spans, sqlSpan{start, len(src)})
	}
	return spans
}

var (
	goFuncRe = regexp.MustCompile(`(?m)^func\s+(?:\([^)]+\)\s+)?([A-Za-z_][\w]*)\s*(?:\[[^\]]*\])?\s*\([^)]*\)[^{]*\{`)
	goTypeRe = regexp.MustCompile(`(?m)^type\s+([A-Za-z_][\w]*)\s+(?:struct|interface)\s*\{`)
)

func parseGo(filePath, src string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	for _, m := range goTypeRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "class", FilePath: filePath,
			LineStart: lineAt(offsets, m[0]), LineEnd: lineAt(offsets, endBrace),
			Language: "go", BodyText: src[m[0] : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[m[0]:openBrace])),
		})
	}
	for _, m := range goFuncRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		kind := "function"
		if strings.HasPrefix(src[m[0]:m[2]], "func (") {
			kind = "method"
		}
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: kind, FilePath: filePath,
			LineStart: lineAt(offsets, m[0]), LineEnd: lineAt(offsets, endBrace),
			Language: "go", BodyText: src[m[0] : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[m[0]:openBrace])),
		})
	}
	return out
}

var (
	rsFnRe     = regexp.MustCompile(`(?m)^[ \t]*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_][\w]*)[^{]*\{`)
	rsStructRe = regexp.MustCompile(`(?m)^[ \t]*(?:pub(?:\([^)]*\))?\s+)?(?:struct|enum|trait)\s+([A-Za-z_][\w]*)[^{]*\{`)
)

func parseRust(filePath, src string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	for _, m := range rsStructRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "class", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: "rust", BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	for _, m := range rsFnRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "function", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: "rust", BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	return out
}

var (
	javaClassRe  = regexp.MustCompile(`(?m)^[ \t]*(?:(?:public|private|protected|abstract|final|static|sealed)\s+)*(?:class|interface|record|enum)\s+([A-Za-z_][\w]*)[^{]*\{`)
	javaMethodRe = regexp.MustCompile(`(?m)^[ \t]+(?:(?:public|private|protected|static|final|abstract|synchronized|async|virtual|override)\s+)+[A-Za-z_][\w<>, \[\]?]+\s+([A-Za-z_][\w]*)\s*\([^)]*\)[^{]*\{`)
)

func parseJavaLike(filePath, src, lang string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	for _, m := range javaClassRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "class", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: lang, BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	for _, m := range javaMethodRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "method", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: lang, BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	return out
}

var rubyDefRe = regexp.MustCompile(`^([ \t]*)(def|class|module)\s+([A-Za-z_][\w?!.]*)`)

func parseRuby(filePath, src string) []model.CodeSymbol {
	lines := strings.Split(src, "\n")
	var out []model.CodeSymbol
	for i, line := range lines {
		m := rubyDefRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind := "function"
		if m[2] == "class" || m[2] == "module" {
			kind = "class"
		} else if len(m[1]) > 0 {
			kind = "method"
		}
		endLine := i
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "end" && len(leadingIndentRe.FindString(lines[j])) == len(m[1]) {
				endLine = j
				break
			}
		}
		out = append(out, model.CodeSymbol{
			Name: m[3], Type: kind, FilePath: filePath,
			LineStart: i + 1, LineEnd: endLine + 1, Language: "ruby",
			BodyText: strings.TrimLeft(strings.Join(lines[i:endLine+1], "\n"), " \t"), SignatureText: strings.TrimSpace(line),
		})
	}
	return out
}

var (
	phpClassRe = regexp.MustCompile(`(?m)^[ \t]*(?:(?:abstract|final)\s+)?(?:class|interface|trait)\s+([A-Za-z_][\w]*)[^{]*\{`)
	phpFnRe    = regexp.MustCompile(`(?m)^[ \t]*(?:(?:public|private|protected|static|abstract|final)\s+)*function\s+([A-Za-z_][\w]*)\s*\([^)]*\)[^{]*\{`)
)

func parsePHP(filePath, src string) []model.CodeSymbol {
	offsets := lineOffsets(src)
	var out []model.CodeSymbol
	for _, m := range phpClassRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "class", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: "php", BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	for _, m := range phpFnRe.FindAllStringSubmatchIndex(src, -1) {
		openBrace := m[1] - 1
		endBrace := findMatchingBrace(src, openBrace)
		s := m[0] + len(src[m[0]:m[1]]) - len(strings.TrimLeft(src[m[0]:m[1]], " \t"))
		out = append(out, model.CodeSymbol{
			Name: src[m[2]:m[3]], Type: "function", FilePath: filePath,
			LineStart: lineAt(offsets, s), LineEnd: lineAt(offsets, endBrace),
			Language: "php", BodyText: src[s : endBrace+1], SignatureText: strings.TrimSpace(collapseWS(src[s:openBrace])),
		})
	}
	return out
}
