package indexer

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type SourceRecord struct {
	Path    string
	Source  string
	Symbols []model.CodeSymbol
}

type LineSpan struct {
	LineStart int `json:"lineStart"`
	LineEnd   int `json:"lineEnd"`
}

type LocalDeclaration struct {
	Name      string `json:"name"`
	LineStart int    `json:"lineStart"`
	LineEnd   int    `json:"lineEnd"`
	Body      string `json:"body"`
}

type ReferencedDeclResult struct {
	State        string             `json:"state"`
	Declarations []LocalDeclaration `json:"declarations"`
}

type StateWriter struct {
	Name      string `json:"name"`
	LineStart int    `json:"lineStart"`
	LineEnd   int    `json:"lineEnd"`
	HasAwait  bool   `json:"hasAwait,omitempty"`
}

type StateField struct {
	Name      string        `json:"name"`
	LineStart int           `json:"lineStart"`
	LineEnd   int           `json:"lineEnd"`
	Body      string        `json:"body"`
	Writers   []StateWriter `json:"writers"`
}

type StateDependenciesResult struct {
	State  string       `json:"state"`
	Fields []StateField `json:"fields"`
}

var (
	jsTsExtRe       = regexp.MustCompile(`\.[cm]?[jt]sx?$`)
	identRe         = regexp.MustCompile(`\b([A-Za-z_$][\w$]*)\b`)
	dartLocalVarRe  = regexp.MustCompile(`(?m)^[ \t]*(?:final|const|var|late\s+(?:final\s+)?|[A-Za-z_][\w<>, ?\.]+\s+)([A-Za-z_][\w]*)\s*=`)
	jsLocalVarRe    = regexp.MustCompile(`(?m)^[ \t]*(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=`)
	dartFieldDeclRe = regexp.MustCompile(`(?m)^[ \t]*(?:(?:late|final|static|const)\s+)*(?:(?:[A-Za-z_][\w<>, ?\.\[\]]+\s+)?)([A-Za-z_][\w]*)\s*(?:=[^;]+)?;\s*$`)
	tsFieldDeclRe   = regexp.MustCompile(`(?m)^[ \t]*(?:(?:public|private|protected|readonly|static|declare)\s+)*(#?[A-Za-z_$][\w$]*)\s*(?:\?|!)?(?:\s*:\s*[^=;]+)?(?:\s*=\s*[^;]+)?;\s*$`)
	awaitRe         = regexp.MustCompile(`\bawait\b`)
)

func hasBalancedBraces(src string) bool {
	depth := 0
	paren := 0
	for i := 0; i < len(src); i++ {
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
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				return false
			}
		case '(':
			paren++
		case ')':
			paren--
			if paren < 0 {
				return false
			}
		}
	}
	return depth == 0 && paren == 0
}

// InvocationLines finds the exact multi-line call span of call inside owner.
func InvocationLines(record SourceRecord, owner model.CodeSymbol, call model.SymbolCall, maxLines int) *LineSpan {
	if maxLines <= 0 {
		maxLines = 80
	}
	ext := filepath.Ext(record.Path)
	if ext != ".dart" && !jsTsExtRe.MatchString(record.Path) {
		return nil
	}
	if !hasBalancedBraces(record.Source) {
		return nil
	}
	offsets := lineOffsets(record.Source)
	lines := strings.Split(record.Source, "\n")
	if call.LineStart < 1 || call.LineStart > len(lines) {
		return nil
	}
	lineIdx := call.LineStart - 1
	lineStartOff := offsets[lineIdx]
	lineText := lines[lineIdx]

	callPat := regexp.MustCompile(`\b` + regexp.QuoteMeta(call.Callee) + `\s*\(`)
	var spans []LineSpan
	for _, m := range callPat.FindAllStringIndex(lineText, -1) {
		absStart := lineStartOff + m[0]
		openParen := lineStartOff + m[1] - 1
		endParen := findMatchingParen(record.Source, openParen)
		if endParen < openParen {
			continue
		}
		span := LineSpan{
			LineStart: lineAt(offsets, absStart),
			LineEnd:   lineAt(offsets, endParen),
		}
		if span.LineStart >= owner.LineStart && span.LineEnd <= owner.LineEnd && span.LineEnd-span.LineStart+1 <= maxLines {
			spans = append(spans, span)
		}
	}
	if len(spans) == 1 {
		return &spans[0]
	}
	return nil
}

// ReferencedDeclarations extracts bounded local variable declarations referenced inside window within owner.
func ReferencedDeclarations(record SourceRecord, owner model.CodeSymbol, window LineSpan, maxDeclarations, maxBodyChars int) ReferencedDeclResult {
	if maxDeclarations <= 0 {
		maxDeclarations = 4
	}
	if maxBodyChars <= 0 {
		maxBodyChars = 1200
	}
	ext := filepath.Ext(record.Path)
	isDart := ext == ".dart"
	isJS := jsTsExtRe.MatchString(ext)
	if !isDart && !isJS {
		return ReferencedDeclResult{State: "unsupported", Declarations: []LocalDeclaration{}}
	}
	if !hasBalancedBraces(record.Source) {
		return ReferencedDeclResult{State: "syntax-error", Declarations: []LocalDeclaration{}}
	}

	offsets := lineOffsets(record.Source)
	lines := strings.Split(record.Source, "\n")
	if window.LineStart < 1 || window.LineEnd > len(lines) || window.LineStart > window.LineEnd {
		return ReferencedDeclResult{State: "parsed", Declarations: []LocalDeclaration{}}
	}

	windowText := strings.Join(lines[window.LineStart-1:window.LineEnd], "\n")
	refCounts := map[string]int{}
	for _, m := range identRe.FindAllStringSubmatchIndex(windowText, -1) {
		// Skip property access (preceded by '.')
		if m[0] > 0 && windowText[m[0]-1] == '.' {
			continue
		}
		refCounts[windowText[m[2]:m[3]]]++
	}

	ownerStartOff := offsets[max(0, owner.LineStart-1)]
	ownerEndOff := len(record.Source)
	if owner.LineEnd < len(offsets) {
		ownerEndOff = offsets[owner.LineEnd]
	}
	ownerSrc := record.Source[ownerStartOff:ownerEndOff]

	var pat *regexp.Regexp
	if isDart {
		pat = dartLocalVarRe
	} else {
		pat = jsLocalVarRe
	}

	type candidate struct {
		decl       LocalDeclaration
		scopeWidth int
		uses       int
	}
	var cands []candidate
	for _, m := range pat.FindAllStringSubmatchIndex(ownerSrc, -1) {
		name := ownerSrc[m[2]:m[3]]
		uses := refCounts[name]
		if uses == 0 {
			continue
		}
		absStart := ownerStartOff + m[0]
		trimmedStart := absStart + len(ownerSrc[m[0]:m[1]]) - len(strings.TrimLeft(ownerSrc[m[0]:m[1]], " \t"))
		stmtEnd := findStatementEnd(record.Source, ownerStartOff+m[1])
		ls := lineAt(offsets, trimmedStart)
		le := lineAt(offsets, stmtEnd)
		if le >= window.LineStart || ls < owner.LineStart || le > owner.LineEnd {
			continue
		}
		body := record.Source[trimmedStart : stmtEnd+1]
		if len(body) > maxBodyChars {
			continue
		}
		// Check shadowing by a nested function parameter between declaration and window
		if isShadowedInWindow(windowText, name) {
			continue
		}
		cands = append(cands, candidate{
			decl: LocalDeclaration{
				Name:      name,
				LineStart: ls,
				LineEnd:   le,
				Body:      body,
			},
			scopeWidth: ownerEndOff - trimmedStart,
			uses:       uses,
		})
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].scopeWidth != cands[j].scopeWidth {
			return cands[i].scopeWidth < cands[j].scopeWidth
		}
		return cands[i].decl.LineStart > cands[j].decl.LineStart
	})
	nearest := map[string]candidate{}
	for _, c := range cands {
		if _, ok := nearest[c.decl.Name]; !ok {
			nearest[c.decl.Name] = c
		}
	}
	list := make([]candidate, 0, len(nearest))
	for _, c := range nearest {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].uses != list[j].uses {
			return list[i].uses > list[j].uses
		}
		return list[i].decl.LineStart < list[j].decl.LineStart
	})
	if len(list) > maxDeclarations {
		list = list[:maxDeclarations]
	}
	out := make([]LocalDeclaration, len(list))
	for i, c := range list {
		out[i] = c.decl
	}
	return ReferencedDeclResult{State: "parsed", Declarations: out}
}

func isShadowedInWindow(windowText, name string) bool {
	// Detect lambda/function parameter shadowing like (name) => or function(name)
	pat := regexp.MustCompile(`\([^)]*\b` + regexp.QuoteMeta(name) + `\b[^)]*\)\s*(?:=>|\{)`)
	if pat.MatchString(windowText) {
		// Only count as shadowed if every occurrence is inside that closure (approximate check)
		all := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).FindAllStringIndex(windowText, -1)
		if len(all) <= 2 {
			return true
		}
	}
	return false
}

func symbolAt(record SourceRecord, start, end int) *model.CodeSymbol {
	var best *model.CodeSymbol
	bestSpan := 1 << 30
	for i := range record.Symbols {
		s := &record.Symbols[i]
		if s.Type == "class" {
			continue
		}
		if s.LineStart <= start && s.LineEnd >= end {
			sp := s.LineEnd - s.LineStart
			if sp < bestSpan {
				bestSpan = sp
				best = s
			}
		}
	}
	return best
}

// StateDependencies detects same-class field references and writers (with await detection) for Dart and JS/TS.
func StateDependencies(record SourceRecord, owner model.CodeSymbol, maxFields, maxWriters int) StateDependenciesResult {
	if maxFields <= 0 {
		maxFields = 8
	}
	if maxWriters <= 0 {
		maxWriters = 4
	}
	ext := filepath.Ext(record.Path)
	isDart := ext == ".dart"
	isJS := jsTsExtRe.MatchString(ext)
	if !isDart && !isJS {
		return StateDependenciesResult{State: "unsupported", Fields: []StateField{}}
	}
	if !hasBalancedBraces(record.Source) {
		return StateDependenciesResult{State: "syntax-error", Fields: []StateField{}}
	}

	offsets := lineOffsets(record.Source)
	var classRe *regexp.Regexp
	if isDart {
		classRe = dartClassRe
	} else {
		classRe = jsClassRe
	}

	// Find innermost enclosing class
	type clsSpan struct{ start, openBrace, end int }
	var bestCls *clsSpan
	for _, m := range classRe.FindAllStringSubmatchIndex(record.Source, -1) {
		openBrace := strings.LastIndex(record.Source[m[0]:m[1]], "{") + m[0]
		endBrace := findMatchingBrace(record.Source, openBrace)
		if endBrace < openBrace {
			continue
		}
		ls := lineAt(offsets, m[0])
		le := lineAt(offsets, endBrace)
		if ls <= owner.LineStart && le >= owner.LineEnd {
			if bestCls == nil || (endBrace-m[0]) < (bestCls.end-bestCls.start) {
				bestCls = &clsSpan{start: m[0], openBrace: openBrace, end: endBrace}
			}
		}
	}
	if bestCls == nil {
		return StateDependenciesResult{State: "no-class-state", Fields: []StateField{}}
	}

	// Extract top-level field declarations inside class body
	classBody := record.Source[bestCls.openBrace+1 : bestCls.end]
	fieldDecls := map[string]StateField{}
	var declOrder []string
	declPat := tsFieldDeclRe
	if isDart {
		declPat = dartFieldDeclRe
	}
	for _, m := range declPat.FindAllStringSubmatchIndex(classBody, -1) {
		absStart := bestCls.openBrace + 1 + m[0]
		if braceDepthBetween(record.Source, bestCls.openBrace+1, absStart) != 0 {
			continue
		}
		name := classBody[m[2]:m[3]]
		if name == "return" || name == "throw" || name == "super" || name == "this" || name == "import" || name == "export" {
			continue
		}
		lineText := strings.TrimSpace(classBody[m[0]:m[1]])
		// Skip method calls or return statements
		if strings.HasPrefix(lineText, "return ") || strings.HasPrefix(lineText, "//") {
			continue
		}
		trimmedOff := absStart + len(classBody[m[0]:m[1]]) - len(strings.TrimLeft(classBody[m[0]:m[1]], " \t"))
		ls := lineAt(offsets, trimmedOff)
		le := lineAt(offsets, bestCls.openBrace+1+m[1]-1)
		if _, exists := fieldDecls[name]; !exists {
			declOrder = append(declOrder, name)
		}
		fieldDecls[name] = StateField{
			Name:      name,
			LineStart: ls,
			LineEnd:   le,
			Body:      lineText,
			Writers:   []StateWriter{},
		}
	}

	// Determine reads inside owner
	ownerStartOff := offsets[max(0, owner.LineStart-1)]
	ownerEndOff := len(record.Source)
	if owner.LineEnd < len(offsets) {
		ownerEndOff = offsets[owner.LineEnd]
	}
	ownerText := record.Source[ownerStartOff:ownerEndOff]

	reads := []string{}
	readSeen := map[string]bool{}
	for _, name := range declOrder {
		var readPat *regexp.Regexp
		if isDart {
			readPat = regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
		} else {
			readPat = regexp.MustCompile(`\bthis\.` + regexp.QuoteMeta(name) + `\b`)
		}
		if readPat.MatchString(ownerText) && !readSeen[name] {
			readSeen[name] = true
			reads = append(reads, name)
		}
	}

	// Find writers in other symbols inside the same class
	fields := []StateField{}
	for _, name := range reads {
		decl := fieldDecls[name]
		var assignPat *regexp.Regexp
		if isDart {
			assignPat = regexp.MustCompile(`(?:this\.)?\b` + regexp.QuoteMeta(name) + `\s*(?:=|\+=|-=|\*=|/=|\?\?=)[^=]`)
		} else {
			assignPat = regexp.MustCompile(`\bthis\.` + regexp.QuoteMeta(name) + `\s*(?:=|\+=|-=|\*=|/=|\?\?=)[^=]`)
		}
		writerSeen := map[string]bool{}
		for _, m := range assignPat.FindAllStringIndex(classBody, -1) {
			absPos := bestCls.openBrace + 1 + m[0]
			line := lineAt(offsets, absPos)
			sym := symbolAt(record, line, line)
			if sym == nil || (sym.Name == owner.Name && sym.LineStart == owner.LineStart) {
				continue
			}
			// For JS/TS, ignore assignments inside nested `function` declarations/expressions
			if isJS && insideNestedFunction(sym.BodyText, absPos-offsets[max(0, sym.LineStart-1)]) {
				continue
			}
			key := sym.Name + "@" + string(rune(sym.LineStart))
			if writerSeen[key] {
				continue
			}
			writerSeen[key] = true
			hasAwait := awaitRe.MatchString(sym.BodyText)
			decl.Writers = append(decl.Writers, StateWriter{
				Name:      sym.Name,
				LineStart: sym.LineStart,
				LineEnd:   sym.LineEnd,
				HasAwait:  hasAwait,
			})
		}
		if len(decl.Writers) > maxWriters {
			decl.Writers = decl.Writers[:maxWriters]
		}
		fields = append(fields, decl)
		if len(fields) >= maxFields {
			break
		}
	}
	return StateDependenciesResult{State: "parsed", Fields: fields}
}

func insideNestedFunction(symBody string, relPos int) bool {
	if relPos <= 0 || relPos > len(symBody) {
		return false
	}
	fnRe := regexp.MustCompile(`\bfunction\b[^{]*\{`)
	for _, m := range fnRe.FindAllStringIndex(symBody, -1) {
		if m[0] == 0 {
			continue
		}
		open := m[1] - 1
		end := findMatchingBrace(symBody, open)
		if relPos > open && relPos < end {
			return true
		}
	}
	return false
}
