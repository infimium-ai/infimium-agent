package indexer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

type SDKReference struct {
	Documentation          string `json:"documentation,omitempty"`
	DocumentationLineStart int    `json:"documentationLineStart,omitempty"`
	DocumentationLineEnd   int    `json:"documentationLineEnd,omitempty"`
	Implementation         string `json:"implementation,omitempty"`
	ImplementationLineStart int   `json:"implementationLineStart,omitempty"`
	ImplementationLineEnd  int    `json:"implementationLineEnd,omitempty"`
	Scope                  string `json:"scope,omitempty"`
}

type FlutterContract struct {
	QualifiedName string        `json:"qualifiedName"`
	Signature     string        `json:"signature"`
	ReturnType    string        `json:"returnType"`
	Path          string        `json:"path"`
	SourceSha256  string        `json:"sourceSha256"`
	LineStart     int           `json:"lineStart"`
	LineEnd       int           `json:"lineEnd"`
	Reference     *SDKReference `json:"reference,omitempty"`
	Scope         string        `json:"scope,omitempty"`
}

type SDKManifestEntry struct {
	Path   string `json:"path"`
	Sha256 string `json:"sha256"`
}

type FlutterContractsCapture struct {
	State          string             `json:"state"`
	CaptureVersion int                `json:"captureVersion,omitempty"`
	Root           string             `json:"root,omitempty"`
	ConfigHash     string             `json:"configHash,omitempty"`
	Task           string             `json:"task,omitempty"`
	Imports        []string           `json:"imports,omitempty"`
	Manifest       []SDKManifestEntry `json:"manifest"`
	Hash           string             `json:"hash,omitempty"`
	Contracts      []FlutterContract  `json:"contracts"`
	Limitations    []string           `json:"limitations"`
}

type SelectedFlutterResult struct {
	Contracts   []FlutterContract `json:"contracts"`
	Limitations []string          `json:"limitations"`
}

type DartSourceFile struct {
	Path   string
	Source string
}

type CaptureFlutterOptions struct {
	SDKRoot       string
	Task          string
	MaxFiles      int
	MaxFileBytes  int
	MaxTotalBytes int
}

func InstalledFlutterRoot() string {
	if envRoot := os.Getenv("FLUTTER_ROOT"); envRoot != "" {
		if rp, err := filepath.EvalSymlinks(envRoot); err == nil {
			return rp
		}
	}
	if bin, err := exec.LookPath("flutter"); err == nil {
		if rp, err := filepath.EvalSymlinks(bin); err == nil {
			if root, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(rp), "..")); err == nil {
				return root
			}
		}
	}
	return ""
}

var (
	sdkMemberSigRe = regexp.MustCompile(`(?m)^[ \t]+(?:(?:static|external|factory|const|abstract)\s+)*(?:([A-Za-z_][\w<>, ?\.\[\]]*)\s+)?(?:(get|set)\s+)?([A-Za-z_][\w]*)\s*(?:\([^)]*\))?\s*(?:async\s*\*?\s*)?(\{|=>|;)`)
	capIdentRe     = regexp.MustCompile(`\b[A-Z][A-Za-z0-9_$]*\b`)
	wordTokenRe    = regexp.MustCompile(`[A-Za-z_$][A-Za-z0-9_$]*`)
)

func extractFlutterSignatures(src, pkgPath, sourceSha256 string) []FlutterContract {
	offsets := lineOffsets(src)
	lines := strings.Split(src, "\n")
	var rows []FlutterContract

	for _, cm := range dartClassRe.FindAllStringSubmatchIndex(src, -1) {
		className := src[cm[2]:cm[3]]
		if strings.HasPrefix(className, "_") {
			continue
		}
		openBrace := strings.LastIndex(src[cm[0]:cm[1]], "{") + cm[0]
		endBrace := findMatchingBrace(src, openBrace)
		if endBrace < openBrace {
			continue
		}
		body := src[openBrace+1 : endBrace]
		for _, mm := range sdkMemberSigRe.FindAllStringSubmatchIndex(body, -1) {
			absStart := openBrace + 1 + mm[0]
			if braceDepthBetween(src, openBrace+1, absStart) != 0 {
				continue
			}
			name := body[mm[6]:mm[7]]
			if name == "" || strings.HasPrefix(name, "_") || dartKeywords[name] {
				continue
			}
			retType := ""
			if mm[2] >= 0 && mm[3] >= 0 {
				retType = strings.TrimSpace(body[mm[2]:mm[3]])
			}
			delim := body[mm[8]:mm[9]]
			sigText := strings.TrimSpace(body[mm[0] : mm[8]])
			if len(sigText) > 800 {
				continue
			}
			ls := lineAt(offsets, absStart+len(body[mm[0]:mm[1]])-len(strings.TrimLeft(body[mm[0]:mm[1]], " \t")))
			le := lineAt(offsets, openBrace+1+mm[8])

			// Adjacent documentation comments (///)
			docEnd := ls - 2
			docStart := docEnd
			for docStart >= 0 && strings.HasPrefix(strings.TrimSpace(lines[docStart]), "///") {
				docStart--
			}
			docStart++
			var ref SDKReference
			hasRef := false
			if docStart <= docEnd && docEnd >= 0 {
				docText := strings.Join(lines[docStart:docEnd+1], "\n")
				if len(docText) <= 1600 {
					ref.Documentation = docText
					ref.DocumentationLineStart = docStart + 1
					ref.DocumentationLineEnd = docEnd + 1
					hasRef = true
				}
			}
			// Adjacent implementation body if present
			if delim == "{" {
				implEnd := findMatchingBrace(src, openBrace+1+mm[8])
				if implEnd > openBrace+1+mm[8] {
					implText := src[openBrace+1+mm[8] : implEnd+1]
					if len(implText) <= 1600 {
						ref.Implementation = implText
						ref.ImplementationLineStart = lineAt(offsets, openBrace+1+mm[8])
						ref.ImplementationLineEnd = lineAt(offsets, implEnd)
						hasRef = true
					}
				}
			} else if delim == "=>" {
				implEnd := findStatementEnd(src, openBrace+1+mm[8])
				if implEnd > openBrace+1+mm[8] {
					implText := src[openBrace+1+mm[8] : implEnd+1]
					if len(implText) <= 1600 {
						ref.Implementation = implText
						ref.ImplementationLineStart = lineAt(offsets, openBrace+1+mm[8])
						ref.ImplementationLineEnd = lineAt(offsets, implEnd)
						hasRef = true
					}
				}
			}

			var refPtr *SDKReference
			if hasRef {
				ref.Scope = "Hash-pinned SDK wrapper source and documentation only. Platform-channel behavior, permission and cancellation guarantees remain unverified."
				refPtr = &ref
			}
			rows = append(rows, FlutterContract{
				QualifiedName: className + "." + name,
				Signature:     sigText,
				ReturnType:    retType,
				Path:          pkgPath,
				SourceSha256:  sourceSha256,
				LineStart:     ls,
				LineEnd:       le,
				Reference:     refPtr,
				Scope:         "Exact installed SDK declaration only; not platform behavior, permission, dispatch or availability proof.",
			})
		}
	}
	return rows
}

func CaptureFlutterContracts(project string, files []DartSourceFile, opts ...CaptureFlutterOptions) (FlutterContractsCapture, error) {
	maxFiles := 24
	maxFileBytes := 1048576
	maxTotalBytes := 2097152
	sdkRoot := ""
	task := ""
	sdkRootSet := false
	if len(opts) > 0 {
		o := opts[0]
		if o.MaxFiles != 0 {
			maxFiles = o.MaxFiles
		}
		if o.MaxFileBytes != 0 {
			maxFileBytes = o.MaxFileBytes
		}
		if o.MaxTotalBytes != 0 {
			maxTotalBytes = o.MaxTotalBytes
		}
		if o.SDKRoot != "" {
			sdkRoot = o.SDKRoot
			sdkRootSet = true
		}
		task = o.Task
	}
	if !sdkRootSet {
		sdkRoot = InstalledFlutterRoot()
	}
	if maxFiles < 1 || maxFiles > 64 || maxFileBytes < 1 || maxFileBytes > 1048576 || maxTotalBytes < 1 || maxTotalBytes > 8388608 {
		return FlutterContractsCapture{}, errors.New("Invalid bounded SDK capture.")
	}

	var dartFiles []DartSourceFile
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".dart") {
			dartFiles = append(dartFiles, f)
		}
	}
	if len(dartFiles) == 0 {
		return FlutterContractsCapture{State: "not-applicable", Contracts: []FlutterContract{}, Manifest: []SDKManifestEntry{}, Limitations: []string{}}, nil
	}
	empty := func(reason string) FlutterContractsCapture {
		return FlutterContractsCapture{State: "unavailable", Contracts: []FlutterContract{}, Manifest: []SDKManifestEntry{}, Limitations: []string{reason}}
	}
	if sdkRoot == "" {
		return empty("Installed Flutter SDK was not found. Flutter API contracts remain unverified."), nil
	}

	root, err := filepath.EvalSymlinks(sdkRoot)
	if err != nil {
		return empty("Flutter package binding is unavailable or invalid. No SDK contract was asserted."), nil
	}
	lib, err := filepath.EvalSymlinks(filepath.Join(root, "packages/flutter/lib"))
	if err != nil || !util.Inside(root, lib) {
		return empty("Flutter SDK library escaped its installed root."), nil
	}
	projReal, err := filepath.EvalSymlinks(project)
	if err != nil {
		return empty("Flutter package binding is unavailable or invalid. No SDK contract was asserted."), nil
	}
	configPath := filepath.Join(project, ".dart_tool/package_config.json")
	canonical, err := filepath.EvalSymlinks(configPath)
	if err != nil || !util.Inside(projReal, canonical) {
		return empty("Project package configuration is outside its root or too large."), nil
	}
	st, err := os.Stat(canonical)
	if err != nil || st.Size() > int64(maxFileBytes) {
		return empty("Project package configuration is outside its root or too large."), nil
	}
	cfgBytes, err := os.ReadFile(canonical)
	if err != nil {
		return empty("Flutter package binding is unavailable or invalid. No SDK contract was asserted."), nil
	}
	configHash := util.SHA256Hex(cfgBytes)
	var cfg struct {
		Packages []struct {
			Name       string `json:"name"`
			RootURI    string `json:"rootUri"`
			PackageURI string `json:"packageUri"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return empty("Flutter package binding is unavailable or invalid. No SDK contract was asserted."), nil
	}
	var bindingRootURI, bindingPkgURI string
	for _, pkg := range cfg.Packages {
		if pkg.Name == "flutter" {
			bindingRootURI = pkg.RootURI
			bindingPkgURI = pkg.PackageURI
			break
		}
	}
	if bindingRootURI == "" || bindingPkgURI != "lib/" {
		return empty("Project Flutter binding differs from the trusted installed SDK. No SDK contract was asserted."), nil
	}
	resolvedBinding := resolvePackageURI(configPath, bindingRootURI)
	expectedSDK, err1 := filepath.EvalSymlinks(filepath.Join(root, "packages/flutter"))
	actualSDK, err2 := filepath.EvalSymlinks(resolvedBinding)
	if err1 != nil || err2 != nil || actualSDK != expectedSDK {
		return empty("Project Flutter binding differs from the trusted installed SDK. No SDK contract was asserted."), nil
	}

	importsSet := map[string]bool{}
	namesSet := map[string]bool{}
	limitations := []string{}
	for _, f := range dartFiles {
		if !hasBalancedBraces(f.Source) {
			limitations = append(limitations, f.Path+": SDK import parsing unavailable; no import absence proof.")
			continue
		}
		for _, imp := range ExtractImportsFromSource(f.Source, "dart") {
			if strings.HasPrefix(imp, "package:flutter/") {
				importsSet[strings.TrimPrefix(imp, "package:flutter/")] = true
			}
		}
		for _, tok := range capIdentRe.FindAllString(f.Source, -1) {
			for _, w := range util.Terms(tok) {
				namesSet[w] = true
			}
		}
	}

	focusSet := map[string]bool{}
	for _, w := range util.Terms(task) {
		focusSet[w] = true
	}

	type sdkCandidate struct {
		relPath string
		words   []string
		score   float64
	}
	var candidates []sdkCandidate
	_ = filepath.WalkDir(lib, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".dart") {
			return nil
		}
		rel, rErr := filepath.Rel(lib, p)
		if rErr != nil {
			return nil
		}
		base := strings.TrimSuffix(filepath.Base(rel), ".dart")
		candidates = append(candidates, sdkCandidate{relPath: filepath.ToSlash(rel), words: util.Terms(base)})
		return nil
	})
	freq := map[string]int{}
	for _, c := range candidates {
		for _, w := range c.words {
			freq[w]++
		}
	}
	var ranked []sdkCandidate
	for _, c := range candidates {
		var score float64
		for _, w := range c.words {
			f := float64(freq[w])
			if f == 0 {
				f = 1
			}
			if focusSet[w] {
				score += 8.0 / f
			} else if namesSet[w] {
				score += 1.0 / f
			}
		}
		if score > 0 {
			c.score = score
			ranked = append(ranked, c)
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].relPath < ranked[j].relPath
	})

	limit := min(len(ranked), maxFiles)
	seen := map[string]bool{}
	manifest := []SDKManifestEntry{}
	contracts := []FlutterContract{}
	used := 0

	for _, cand := range ranked[:limit] {
		if len(manifest) >= maxFiles {
			break
		}
		requested := filepath.Join(lib, filepath.FromSlash(cand.relPath))
		real, err := filepath.EvalSymlinks(requested)
		if err != nil {
			limitations = append(limitations, "SDK export unavailable; no contract absence proof.")
			continue
		}
		if !util.Inside(lib, real) || !strings.HasSuffix(real, ".dart") {
			limitations = append(limitations, "SDK export escaped the trusted library or was not Dart; excluded.")
			continue
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		info, err := os.Stat(real)
		relName, _ := filepath.Rel(lib, real)
		relSlash := filepath.ToSlash(relName)
		if err != nil || !info.Mode().IsRegular() || info.Size() > int64(maxFileBytes) || used+int(info.Size()) > maxTotalBytes {
			limitations = append(limitations, "SDK source omitted by byte budget: package:flutter/"+relSlash+".")
			continue
		}
		rawBytes, err := os.ReadFile(real)
		if err != nil {
			limitations = append(limitations, "SDK export unavailable; no contract absence proof.")
			continue
		}
		used += len(rawBytes)
		srcHash := util.SHA256Hex(rawBytes)
		manifest = append(manifest, SDKManifestEntry{Path: relSlash, Sha256: srcHash})
		srcStr := string(rawBytes)
		if !hasBalancedBraces(srcStr) {
			limitations = append(limitations, "SDK syntax unsupported: package:flutter/"+relSlash+"; signatures omitted.")
			continue
		}
		contracts = append(contracts, extractFlutterSignatures(srcStr, "package:flutter/"+relSlash, srcHash)...)
	}
	if len(ranked) > maxFiles {
		limitations = append(limitations, "Flutter SDK signature retrieval reached its file budget; uncaptured APIs remain unknown.")
	}

	importsList := make([]string, 0, len(importsSet))
	for imp := range importsSet {
		importsList = append(importsList, imp)
	}
	sort.Strings(importsList)

	identity := struct {
		CaptureVersion int                `json:"captureVersion"`
		Root           string             `json:"root"`
		ConfigHash     string             `json:"configHash"`
		Task           string             `json:"task"`
		Imports        []string           `json:"imports"`
		Manifest       []SDKManifestEntry `json:"manifest"`
	}{
		CaptureVersion: 3,
		Root:           root,
		ConfigHash:     configHash,
		Task:           task,
		Imports:        importsList,
		Manifest:       manifest,
	}

	return FlutterContractsCapture{
		State:          "captured-signatures",
		CaptureVersion: identity.CaptureVersion,
		Root:           identity.Root,
		ConfigHash:     identity.ConfigHash,
		Task:           identity.Task,
		Imports:        identity.Imports,
		Manifest:       identity.Manifest,
		Hash:           util.HashJSON(identity),
		Contracts:      contracts,
		Limitations:    dedupStrings(limitations),
	}, nil
}

func resolvePackageURI(configPath, rootURI string) string {
	if strings.HasPrefix(rootURI, "file://") {
		if u, err := url.Parse(rootURI); err == nil {
			return u.Path
		}
	}
	return filepath.Join(filepath.Dir(configPath), filepath.FromSlash(rootURI))
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func SelectedFlutterContracts(captured *FlutterContractsCapture, text string, maxContracts, maxChars int) SelectedFlutterResult {
	if captured == nil {
		return SelectedFlutterResult{Contracts: []FlutterContract{}, Limitations: []string{}}
	}
	if maxContracts <= 0 {
		maxContracts = 12
	}
	if maxChars <= 0 {
		maxChars = 3000
	}
	words := map[string]bool{}
	for _, w := range wordTokenRe.FindAllString(text, -1) {
		words[strings.ToLower(w)] = true
	}
	var primary []FlutterContract
	inPrimary := map[int]bool{}
	for i, row := range captured.Contracts {
		parts := strings.SplitN(row.QualifiedName, ".", 2)
		if words[strings.ToLower(parts[0])] {
			primary = append(primary, row)
			inPrimary[i] = true
		}
	}
	sort.SliceStable(primary, func(i, j int) bool {
		pi := strings.SplitN(primary[i].QualifiedName, ".", 2)
		pj := strings.SplitN(primary[j].QualifiedName, ".", 2)
		mi := len(pi) > 1 && words[strings.ToLower(pi[1])]
		mj := len(pj) > 1 && words[strings.ToLower(pj[1])]
		return mi && !mj
	})
	referenced := map[string]bool{}
	for _, row := range primary {
		for _, tok := range capIdentRe.FindAllString(row.Signature, -1) {
			referenced[tok] = true
		}
	}
	selected := append([]FlutterContract{}, primary...)
	for i, row := range captured.Contracts {
		if inPrimary[i] {
			continue
		}
		owner := strings.SplitN(row.QualifiedName, ".", 2)[0]
		if referenced[owner] {
			selected = append(selected, row)
		}
	}

	contracts := []FlutterContract{}
	refs := []*SDKReference{}
	used := 0
	omitted := 0
	omittedRefs := 0
	for _, row := range selected {
		sig := row
		sig.Scope = ""
		sig.Reference = nil
		b, _ := json.Marshal(sig)
		if len(contracts) >= maxContracts || used+len(b) > maxChars {
			omitted++
			continue
		}
		contracts = append(contracts, sig)
		refs = append(refs, row.Reference)
		used += len(b)
	}

	for _, section := range []string{"documentation", "implementation"} {
		for i := range contracts {
			ref := refs[i]
			if ref == nil {
				continue
			}
			if section == "documentation" && ref.Documentation == "" {
				continue
			}
			if section == "implementation" && ref.Implementation == "" {
				continue
			}
			curBytes, _ := json.Marshal(contracts[i])
			next := contracts[i]
			var nextRef SDKReference
			if next.Reference != nil {
				nextRef = *next.Reference
			}
			if section == "documentation" {
				nextRef.Documentation = ref.Documentation
				nextRef.DocumentationLineStart = ref.DocumentationLineStart
				nextRef.DocumentationLineEnd = ref.DocumentationLineEnd
			} else {
				nextRef.Implementation = ref.Implementation
				nextRef.ImplementationLineStart = ref.ImplementationLineStart
				nextRef.ImplementationLineEnd = ref.ImplementationLineEnd
			}
			next.Reference = &nextRef
			nextBytes, _ := json.Marshal(next)
			delta := len(nextBytes) - len(curBytes)
			if used+delta > maxChars {
				omittedRefs++
				continue
			}
			contracts[i] = next
			used += delta
		}
	}

	lims := []string{}
	for i := 0; i < len(captured.Limitations) && i < 4; i++ {
		lims = append(lims, captured.Limitations[i])
	}
	if omitted > 0 {
		lims = append(lims, fmt.Sprintf("%d matching SDK declarations omitted by packet budget; no absence proof.", omitted))
	}
	if omittedRefs > 0 {
		lims = append(lims, fmt.Sprintf("%d complete SDK reference sections omitted by packet budget; uncaptured behavior remains unknown.", omittedRefs))
	}
	return SelectedFlutterResult{Contracts: contracts, Limitations: lims}
}

type ClaimField struct {
	Path  []any
	Value string
}

type APIClaimItem struct {
	ID              string
	Design          string
	Actions         []string
	Limitations     []string
	ExistingSymbols []struct {
		Action      string
		Instruction string
	}
	Scenarios []struct {
		Given string
		When  string
		Then  string
	}
}

type APIPlatformContext struct {
	Owner                string            `json:"owner"`
	Coverage             string            `json:"coverage"`
	CapturedDeclarations []FlutterContract `json:"capturedDeclarations"`
}

type APIClaimIssue struct {
	Path     []any
	Message  string
	Contract *FlutterContract
	Platform *APIPlatformContext
}

type APIEvidenceInput struct {
	APIContractCoverage string
	APIContracts        []FlutterContract
}

var (
	iconButtonKeyboardFocusableRe = regexp.MustCompile(`(?i)\bIconButton\b[^.;\n]{0,180}\bkeyboardFocusable\s*:`)
	clauseSplitRe                 = regexp.MustCompile(`;|\n|[.!?]\s+`)
	platformAssertionRe           = regexp.MustCompile(`(?i)\b(?:iOS|Android|macOS|Windows|Linux|browsers?)\b[^.;\n]{0,100}\b(?:requires?|needs?|always|never|cannot|does not support|only supports?)\b`)
	platformQualifiedRe           = regexp.MustCompile(`(?i)\b(?:unverified|unknown|not confirmed|verify|inspect|test whether|may|might|if|whether)\b`)
	platformCannotInferRe         = regexp.MustCompile(`(?i)\bcannot be (?:inferred|established|proven|determined)\s+(?:from|by)\s+(?:(?:the|captured|Flutter|installed)\s+)*(?:SDK|declarations?|signatures?)\b`)
	platformHardAssertRe          = regexp.MustCompile(`(?i)\b(?:requires?|always|never|only supports?)\b`)
	futureVoidRe                  = regexp.MustCompile(`^Future\s*<\s*void\s*>$`)
	clipboardWriteRe              = regexp.MustCompile(`(?i)\bClipboard\.write\b`)
	returnsValRe                  = regexp.MustCompile(`(?i)\breturns?\s+(?:(?:a|an|the)\s+)?(?:true|false|boolean|bool|error(?:\s+(?:value|object|result))?|success(?:\s+(?:value|result|flag))?|failure(?:\s+(?:value|result|flag))?)\b`)
	negPrefixRe                   = regexp.MustCompile(`(?i)(?:\bnot|\bnever|\bcannot|\bwithout|n't)\s*$`)
	insideHelperRe                = regexp.MustCompile(`(?i)^\s*(?:Inside|Within)\s+([A-Za-z_$][\w$]*)\s*(?:\([^)]*\))?\s*,`)
	qualAPIRe                     = regexp.MustCompile(`\b[A-Za-z_$][A-Za-z0-9_$]*\.[A-Za-z_$][A-Za-z0-9_$]*\b`)
)

func apiClaimFields(item APIClaimItem, index int) []ClaimField {
	var fields []ClaimField
	if item.Design != "" {
		fields = append(fields, ClaimField{Path: []any{index, "design"}, Value: item.Design})
	}
	for n, v := range item.Actions {
		fields = append(fields, ClaimField{Path: []any{index, "actions", n}, Value: v})
	}
	for n, v := range item.Limitations {
		fields = append(fields, ClaimField{Path: []any{index, "limitations", n}, Value: v})
	}
	for n, sym := range item.ExistingSymbols {
		if sym.Action != "" {
			fields = append(fields, ClaimField{Path: []any{index, "existingSymbols", n, "action"}, Value: sym.Action})
		}
		if sym.Instruction != "" {
			fields = append(fields, ClaimField{Path: []any{index, "existingSymbols", n, "instruction"}, Value: sym.Instruction})
		}
	}
	for n, sc := range item.Scenarios {
		fields = append(fields,
			ClaimField{Path: []any{index, "scenarios", n, "given"}, Value: sc.Given},
			ClaimField{Path: []any{index, "scenarios", n, "when"}, Value: sc.When},
			ClaimField{Path: []any{index, "scenarios", n, "then"}, Value: sc.Then},
		)
	}
	return fields
}

func APIPlatformClaimIssues(items []APIClaimItem, evidence APIEvidenceInput) []APIClaimIssue {
	if evidence.APIContractCoverage != "declaration-signatures-only" && evidence.APIContractCoverage != "declarations-with-bounded-sdk-reference" {
		return nil
	}
	ownerSet := map[string]bool{}
	var owners []string
	for _, row := range evidence.APIContracts {
		o := strings.SplitN(row.QualifiedName, ".", 2)[0]
		if !ownerSet[o] {
			ownerSet[o] = true
			owners = append(owners, o)
		}
	}
	var issues []APIClaimIssue
	for idx, item := range items {
		for _, f := range apiClaimFields(item, idx) {
			if iconButtonKeyboardFocusableRe.MatchString(f.Value) {
				issues = append(issues, APIClaimIssue{
					Path:    f.Path,
					Message: item.ID + ": IconButton has no keyboardFocusable named argument. Use a captured focus API or test the control's keyboard activation without inventing constructor parameters.",
				})
			}
			for _, clause := range clauseSplitRe.Split(f.Value, -1) {
				matchedOwner := ""
				for _, o := range owners {
					re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(o) + `\b`)
					if re.MatchString(clause) {
						matchedOwner = o
						break
					}
				}
				if matchedOwner == "" || !platformAssertionRe.MatchString(clause) {
					continue
				}
				if platformQualifiedRe.MatchString(clause) {
					continue
				}
				if platformCannotInferRe.MatchString(clause) && !platformHardAssertRe.MatchString(clause) {
					continue
				}
				var decls []FlutterContract
				for _, row := range evidence.APIContracts {
					if strings.SplitN(row.QualifiedName, ".", 2)[0] == matchedOwner {
						decls = append(decls, FlutterContract{
							QualifiedName: row.QualifiedName,
							Signature:     row.Signature,
							ReturnType:    row.ReturnType,
							SourceSha256:  row.SourceSha256,
						})
					}
				}
				issues = append(issues, APIClaimIssue{
					Path:    f.Path,
					Message: item.ID + ": unsupported platform behavior claim about " + matchedOwner + ". Captured SDK declarations establish syntax only, not OS permission requirements or runtime behavior. Keep uncaptured platform behavior unknown with a concrete verification action; do not present candidate limitations as documentation.",
					Platform: &APIPlatformContext{
						Owner:                matchedOwner,
						Coverage:             evidence.APIContractCoverage,
						CapturedDeclarations: decls,
					},
				})
			}
		}
	}
	return issues
}

func APIResultClaimIssues(items []APIClaimItem, evidence APIEvidenceInput) []APIClaimIssue {
	var issues []APIClaimIssue
	for i := range evidence.APIContracts {
		contract := evidence.APIContracts[i]
		if !futureVoidRe.MatchString(contract.ReturnType) {
			continue
		}
		conflict := false
		for _, other := range evidence.APIContracts {
			if other.QualifiedName == contract.QualifiedName && other.ReturnType != contract.ReturnType {
				conflict = true
				break
			}
		}
		if conflict {
			continue
		}
		escaped := regexp.QuoteMeta(contract.QualifiedName)
		refRe := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+escaped+`(?![A-Za-z0-9_$])`, regexp2.IgnoreCase)
		failCompRe := regexp2.MustCompile(`(?<![A-Za-z0-9_$])`+escaped+`(?![A-Za-z0-9_$])[^.;\n]{0,140}\b(?:completes?|completion)\s+with\s+(?:a\s+)?failure(?:\s+(?:state|value|result))?\b`, regexp2.IgnoreCase)

		for idx, item := range items {
			for _, f := range apiClaimFields(item, idx) {
				for _, clause := range clauseSplitRe.Split(f.Value, -1) {
					if contract.QualifiedName == "Clipboard.setData" && clipboardWriteRe.MatchString(clause) {
						cCopy := contract
						issues = append(issues, APIClaimIssue{
							Path:     f.Path,
							Message:  item.ID + ": captured Clipboard API uses Clipboard.setData; Clipboard.write is not established by the pinned SDK declaration.",
							Contract: &cCopy,
						})
					}
					matched, _ := refRe.MatchString(clause)
					if !matched {
						continue
					}
					if fc, _ := failCompRe.MatchString(clause); fc {
						cCopy := contract
						issues = append(issues, APIClaimIssue{
							Path:     f.Path,
							Message:  fmt.Sprintf("%s: %s returns %s; a completed void future has no failure state. Model a rejected or throwing write, not an alternate result value.", item.ID, contract.QualifiedName, contract.ReturnType),
							Contract: &cCopy,
						})
					}
					allMatches := returnsValRe.FindAllStringIndex(clause, -1)
					badReturn := false
					for _, loc := range allMatches {
						prefix := clause[:loc[0]]
						matchStr := clause[loc[0]:loc[1]]
						if negPrefixRe.MatchString(prefix) {
							continue
						}
						if hm := insideHelperRe.FindStringSubmatch(clause); len(hm) > 1 &&
							strings.HasPrefix(strings.ToLower(matchStr), "return ") &&
							regexp.MustCompile(`(?i)\b(?:await|completion)\b`).MatchString(prefix) &&
							regexp.MustCompile(`(?i)\bcatch\b`).MatchString(prefix) &&
							regexp.MustCompile(`(?i)\b(?:and|then)\s*$`).MatchString(prefix) {
							continue
						}
						owners := qualAPIRe.FindAllString(prefix, -1)
						if len(owners) > 0 && strings.EqualFold(owners[len(owners)-1], contract.QualifiedName) {
							badReturn = true
							break
						}
					}
					if badReturn {
						cCopy := contract
						issues = append(issues, APIClaimIssue{
							Path:     f.Path,
							Message:  fmt.Sprintf("%s: %s has captured return type %s, not a boolean result or returned error value. Await completion and define failure handling using the actual API contract; do not invent success/failure return values.", item.ID, contract.QualifiedName, contract.ReturnType),
							Contract: &cCopy,
						})
					}
				}
			}
		}
	}
	return issues
}

func AssertAPIResultClaims(items []APIClaimItem, evidence APIEvidenceInput) error {
	issues := append(APIResultClaimIssues(items, evidence), APIPlatformClaimIssues(items, evidence)...)
	if len(issues) == 0 {
		return nil
	}
	msgs := make([]string, len(issues))
	for i, iss := range issues {
		msgs[i] = iss.Message
	}
	return errors.New(strings.Join(msgs, " "))
}
