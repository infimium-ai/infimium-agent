package planning

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/indexer"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

type SourceWindowEntry struct {
	ID               string `json:"id,omitempty"`
	FileID           string `json:"fileId,omitempty"`
	Path             string `json:"path,omitempty"`
	Name             string `json:"name,omitempty"`
	Caller           string `json:"caller,omitempty"`
	Callee           string `json:"callee,omitempty"`
	LocalName        string `json:"localName,omitempty"`
	RelatedWindowID  string `json:"relatedWindowId,omitempty"`
	Purpose          string `json:"purpose,omitempty"`
	ArgumentCoverage string `json:"argumentCoverage,omitempty"`
	LineStart        int    `json:"lineStart,omitempty"`
	LineEnd          int    `json:"lineEnd,omitempty"`
	Lines            []int  `json:"lines,omitempty"`
	SourceSha256     string `json:"sourceSha256,omitempty"`
	Body             string `json:"body"`
	Encoding         string `json:"encoding,omitempty"`
	RemovedIndent    string `json:"removedIndent,omitempty"`
	IndentedLines    []int  `json:"indentedLines,omitempty"`
	RawBodySha256    string `json:"rawBodySha256,omitempty"`
	Completeness     string `json:"completeness,omitempty"`
	Priority         bool   `json:"priority,omitempty"`
	Interpretation   string `json:"interpretation,omitempty"`
}

type SourcePresenceEntry struct {
	FileID         string   `json:"fileId,omitempty"`
	Path           string   `json:"path,omitempty"`
	Names          []string `json:"names"`
	OmittedNames   int      `json:"omittedNames"`
	Interpretation string   `json:"interpretation,omitempty"`
}

type AvailabilityEntry struct {
	FileID string `json:"fileId,omitempty"`
	Path   string `json:"path,omitempty"`
	Name   string `json:"name"`
	State  string `json:"state"`
}

type ContractEvidenceEntry struct {
	ID             string         `json:"id,omitempty"`
	Path           string         `json:"path"`
	SourceSha256   string         `json:"sourceSha256,omitempty"`
	Body           string         `json:"body"`
	Completeness   string         `json:"completeness"`
	RetrievalHints map[string]any `json:"retrievalHints,omitempty"`
	Interpretation string         `json:"interpretation,omitempty"`
	SQLOwnership   map[string]any `json:"sqlOwnership,omitempty"`
}

type SnapshotEvidence struct {
	Symbols                []indexer.EvidenceSymbol     `json:"symbols"`
	Contracts              []ContractEvidenceEntry      `json:"contracts,omitempty"`
	APIContracts           []indexer.FlutterContract    `json:"apiContracts,omitempty"`
	APIContractCoverage    string                       `json:"apiContractCoverage,omitempty"`
	APIContractScope       string                       `json:"apiContractScope,omitempty"`
	APIContractLimitations []string                     `json:"apiContractLimitations,omitempty"`
	Availability           []AvailabilityEntry          `json:"availability,omitempty"`
	SourcePresence         []SourcePresenceEntry        `json:"sourcePresence,omitempty"`
	SourceWindows          []SourceWindowEntry          `json:"sourceWindows,omitempty"`
	StateFlow              []StateFlowLink              `json:"stateFlow,omitempty"`
	CallersInterpretation  string                       `json:"callersInterpretation,omitempty"`
	Authorization          []indexer.AuthInventoryEntry `json:"authorization,omitempty"`
	Limitations            []string                     `json:"limitations,omitempty"`
	Coverage               map[string]any               `json:"coverage,omitempty"`
	Selection              map[string]any               `json:"selection,omitempty"`
	RequiredReviewOwners   []map[string]any             `json:"requiredReviewOwners,omitempty"`
}

var (
	authAssertionRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:access(?: restrictions)?|authorization|permissions|tenant isolation|vendor isolation|data isolation)\b[^.;\n]{0,150}\b(?:enforced|guaranteed|protected|secured|ensured|preserved|maintained)\s+(?:via|by|through|using)\b`),
		regexp.MustCompile(`(?i)\b(?:RLS|row.level security|access polic(?:y|ies))\b[^.;\n]{0,100}\b(?:enforces?|ensures?|guarantees?|protects?|secures?)\b`),
		regexp.MustCompile(`(?i)\b(?:preserv\w*|maintain\w*|enforc\w*|ensur\w*)\s+(?:vendor |tenant |account )?(?:access|authorization|isolation)\b[^.;\n]{0,100}\b(?:via|by|through|using)\b[^.;\n]{0,100}\b\w*(?:filter|fetch|counter|query|snapshot)\w*\b`),
		regexp.MustCompile(`(?i)\b(?:vendor|tenant|account)\s+access\b[^.;\n]{0,50}\b(?:via|through|using)\b[^.;\n]{0,100}\b\w*(?:filter|fetch|counter|query|snapshot)\w*\b`),
		regexp.MustCompile(`(?i)\b(?:filters?|queries|fetch)\b[^.;\n]{0,100}\b(?:enforc\w*|ensur\w*|preserv\w*|maintain\w*)\b[^.;\n]{0,50}\b(?:access|authorization|isolation)\b`),
		regexp.MustCompile(`(?i)\b\w*(?:filter|fetch|counter|snapshot|query|uuid|identifier)\w*\b[^.;\n]{0,120}\b(?:to enforce|enforces?|guarantees?)\b[^.;\n]{0,60}\b(?:vendor|tenant|account|access|authorization)\b`),
		regexp.MustCompile(`(?i)\bassum\w*\b[^.;\n]{0,100}\b(?:respects?|enforces?|protects?|secures?|guarantees?)\b[^.;\n]{0,60}\b(?:auth\w*|access|permissions|isolation)\b`),
		regexp.MustCompile(`(?i)\bassum\w*\b[^.;\n]{0,120}\b(?:blocks?|rejects?|denies|denied)\b[^.;\n]{0,100}\b(?:auth\w*|unauthori[sz]ed|unauthenticated|access|permissions?|isolation|cross[- ]tenant|another tenant|forged)\b`),
	}
	authSentenceSplitRe      = regexp2.MustCompile(`(?<=[.!?;])\s+|,|\b(?:but|although|however)\b`, regexp2.IgnoreCase)
	normativeBoundaryRe      = regexp.MustCompile(`(?i)^\s*(?:the\s+)?(?:backend(?:\s+RLS)?|server[- ]side(?:\s+policies)?|RLS|row[- ]level security)\b[^.;]*\b(?:must|should|needs? to|is required to)\b[^.;]*\b(?:protect|enforce|ensure|reject|deny|secure|preserve)\w*\b`)
	assumedFactRe            = regexp.MustCompile(`(?i)\b(?:already|currently|assum\w*|confirmed|verified)\b`)
	clientMechRe             = regexp.MustCompile(`(?i)\b(?:via|by|through|using)\b[^.;]{0,100}\b(?:client|filters?|snapshots?|identifiers?|fetch|query selection)\b`)
	mixedClientSubjectRe     = regexp.MustCompile(`(?i)\b(?:and|or)\s+(?:the\s+)?(?:client|\w*(?:filter|fetch|counter|snapshot|query)\w*)\b`)
	inspectionOnlyRe         = regexp.MustCompile(`(?i)^\s*(?:inspect|audit|verify|test)\b[^.!?;]*\b(?:server|backend|RLS|policies|authorization boundary)\b[^.!?;]*\b(?:to confirm|to verify|to test|whether)\b[^.!?;]*[.!?;]?\s*$`)
	inspectionDisqualRe      = regexp.MustCompile(`(?i)\b(?:and|or|but|however|already|currently|assume|guaranteed)\b`)
	negConditionalRe         = regexp.MustCompile(`(?i)^\s*if\s+\w*(?:fetch|query|filter|snapshot)\w*(?:\(\))?\s+(?:does not|do not|cannot|never)\s+(?:prove|establish|enforce|guarantee|ensure|preserve|protect|secure)\b[^.;]*$`)
	conjRe                   = regexp.MustCompile(`(?i)\b(?:and|or|but|however)\b`)
	conjAltRe                = regexp.MustCompile(`(?i)\b(?:and|or|but|although|however)\b`)
	narrowDenialRe           = regexp.MustCompile(`(?i)^\s*(?:(?:client[- ]side|client)\s+)?(?:filters?|filtering|queries|query selection|fetch(?:\(\))?|a fetch method|snapshots?)\s+(?:alone\s+)?(?:does not|do not|cannot|never)\s+(?:prove|establish|guarantee|enforce|ensure|preserve|protect|secure)\s+(?:(?:backend|server[- ]side|existing|current)\s+)*(?:auth\w*|access\b|permissions?\b|tenant isolation\b|vendor isolation\b)[^.!?;]*[.!?;]?\s*$`)
	doNotAssumeRe            = regexp.MustCompile(`(?i)\b(?:do not|never|must not|cannot)\s+assum\w*\b`)
	unverifiedQualRe         = regexp.MustCompile(`(?i)\b(?:unverified|unknown|not (?:verified|established|proven|enforced)|whether|must be verified|requires verification)\b`)
	assumeWordRe             = regexp.MustCompile(`(?i)\bassum\w*\b`)
	proposedBoundaryRe       = regexp.MustCompile(`(?i)\b(?:proposed|new)\s+(?:server|backend|policy|RPC|authorization|access boundary)\b`)
	clientSelRe              = regexp.MustCompile(`(?i)\b\w*(?:filter|fetch|counter|snapshot|query)\w*\b`)
	verifyPrefixRe           = regexp.MustCompile(`(?i)^\s*(?:verify|inspect|test|confirm|audit|assess|check)\b`)
	dartLibPathRe            = regexp.MustCompile(`^lib/.*\.dart$`)
	fromLiteralRe            = regexp.MustCompile(`\.from\s*\(\s*['"]`)
	reqAccessBoundaryRe      = regexp.MustCompile(`(?i)\bauth(?:entication|orization)\b|\baccess restrictions\b|\b(?:vendor|tenant|organisation|organization|account) isolation\b|\bonly (?:view|read|access) (?:its|their|his|her|our|your) own data\b`)
	advInput1Re              = regexp.MustCompile(`(?i)\b(?:unauthenticated|unauthorized|unauthorised|forged|another (?:vendor|tenant|account)|different (?:vendor|tenant|account)|cross[- ](?:vendor|tenant|account))\b`)
	advInput2Re              = regexp.MustCompile(`(?i)\b(?:has no|have no|without|missing|lacks?)\s+(?:(?:valid|auth|authentication|session|access)\s+){0,3}(?:token|credentials?)\b|\b(?:invalid|expired|revoked)(?:/expired)?\s+(?:(?:auth|authentication|session|access)\s+){0,2}(?:token|credentials?)\b|\bwithout valid (?:authentication|authorization)\b`)
	advInput3Re              = regexp.MustCompile(`(?i)\b(?:without|lacks?|has no|have no|does not have|not granted)\s+(?:(?:vendor|tenant|account|read|write|view|order)\s+)?(?:access|permissions?|authorization)\s+(?:to|for|on|over)\b|\bnot authori[sz]ed\s+to\s+(?:read|view|access|request|export)\b`)
	advPermittedRe           = regexp.MustCompile(`(?i)\b(?:vendor|tenant|account|counter)\s+([A-Z]|\d+)\b[^.;]{0,35}\baccess\b|\baccess\s+(?:only\s+)?to\s+(?:vendor|tenant|account|counter)\s+([A-Z]|\d+)\b`)
	advRequestedRe           = regexp.MustCompile(`(?i)\b(?:export|request|read|access)\w*\b[^.;]{0,70}\b(?:vendor|tenant|account|counter)\s+([A-Z]|\d+)\b`)
	leakRe                   = regexp.MustCompile(`(?i)\b(returns?|exposes?|leaks?)\s+(?:(?:the|any)\s+)?(?:rows from any|unauthorized|unauthorised|protected|another (?:vendor|tenant|account))\b`)
	leakNegPrefixRe          = regexp.MustCompile(`(?:\bnot|\bnever|\bcannot|\bwithout)\s*$`)
	leakToCallerRe           = regexp.MustCompile(`(?i)\bto (?:the )?(?:caller|client|requester|user)\b`)
	leakWhenNoCheck1Re       = regexp.MustCompile(`(?i)\breturns?\s+(?:the\s+)?(?:rows|records|data)\b[^.;]{0,100}\bto (?:the )?(?:caller|client|requester|user)\b[^.;]{0,100}\bwithout\s+(?:checking|validating|verifying|enforcing)\b`)
	leakWhenNoCheck2Re       = regexp.MustCompile(`(?i)\bwithout\s+(?:checking|validating|verifying|enforcing)\b[^.;]{0,100}\breturns?\s+(?:the\s+)?(?:rows|records|data)\b[^.;]{0,100}\bto (?:the )?(?:caller|client|requester|user)\b`)
	mustRejectRe             = regexp.MustCompile(`(?i)\b(?:must|should|need to|plan to)\s+(?:detect|reject|block|test)\b`)
	backendEnfWhenRe         = regexp.MustCompile(`(?i)^\s*(?:the )?backend\s+(?:does not )?enforces?\b`)
	attemptVerbRe            = regexp.MustCompile(`(?i)\b(?:requests?|queries|query|reads?|sends?|calls?|invokes?|fetch(?:es)?|attempts?)\b`)
	denialOutcome1Re         = regexp.MustCompile(`(?i)\b(?:reject|den(?:y|ies|ied)|refus|block|no (?:(?:protected|order|vendor|tenant) )?(?:rows|records|data|export)|401|403|not (?:return|expose|export))\w*\b`)
	denialOutcome2Re         = regexp.MustCompile(`(?i)\breturns?\s+(?:an?\s+)?unauthori[sz]ed\s+(?:response|error)\b`)
	localUiEventRe           = regexp.MustCompile(`(?i)\b(?:copy|copies|copying|clipboard|render(?:s|ing)?|taps?|clicks?)\b`)
	backendBoundaryRe        = regexp.MustCompile(`(?i)\b(?:backend|server[- ]side|server|RLS|row[- ]level security|relation[- ]owned)\b`)
	directTransportRe        = regexp.MustCompile(`(?i)\b(?:direct\s+)?(?:HTTP|SQL|RPC)\s+(?:requests?|quer(?:y|ies)|calls?)\b`)
	directSelectRe           = regexp.MustCompile(`(?i)\b(?:sends?|issues?|executes?)\s+(?:an?\s+)?(?:unauthori[sz]ed\s+)?SELECT\s+(?:quer(?:y|ies)|requests?)\s+(?:to|against|from|on)\s+[A-Za-z_]\w*`)
	backendAttemptVerbRe     = regexp.MustCompile(`(?i)\b(?:requests?|queries|query|reads?|sends?|calls?|invokes?|fetch(?:es)?)\b`)
	boundaryInspectObjRe     = regexp.MustCompile(`(?i)\b(?:RLS|row[- ]level security|(?:authorization|authentication|access) boundary|(?:backend|upstream|server(?:[- ]side)?)\s+(?:(?:actual|existing|relation(?:[- ]owned)?|data[- ]read|read|order|tenant|vendor|access|authorization|authentication)\s+){0,4}(?:authorization|authentication|polic(?:y|ies)|access (?:control|boundary|checks?|restrictions?)|data[- ]read boundary))\b`)
	boundarySplitRe          = regexp.MustCompile(`(?i)[.;,\n]|\b(?:but|however)\b`)
	boundaryNegRe            = regexp.MustCompile(`(?i)\b(?:do not|does not|without|never)\s+(?:inspect|verify|test|audit|confirm|enforce|preserve)\b`)
	boundaryBeforeVerbRe     = regexp2.MustCompile(`\b(?:verify|inspect|test|audit|confirm|enforce|preserve|check)\w*\s+(?:(?!\b(?:clipboard|success|UI|navigation)\b)[^.;]){0,100}$`, regexp2.IgnoreCase)
	boundaryAfterVerbRe      = regexp.MustCompile(`(?i)^[^.;]{0,80}\b(?:must be|will be|is to be)\s+(?:verified|inspected|tested|audited|enforced)\b`)
	modifyActionRe           = regexp.MustCompile(`(?i):\s*modify\s*-`)
	proposedHelperRe         = regexp.MustCompile(`(?i)\b(?:add|create|implement|define)\s+(?:(?:a|an|new|private|async)\s+){0,5}(?:(?:method|helper|function)\s+)?(_[A-Za-z]\w*)\s*(?:method|helper|function)?\b`)
	copyWordRe               = regexp.MustCompile(`(?i)\bcopy\b|clipboard`)
	copyReadbackRe           = regexp.MustCompile(`(?i)\b(?:read\s+(?:the\s+)?clipboard|clipboard\s+readback|Clipboard\.getData)\b`)
	insertVerbRe             = regexp.MustCompile(`(?i)\b(?:insert|add|create|wrap)\b`)
	copyBtnRe                = regexp.MustCompile(`(?i)\b(?:IconButton|copy[- ]order[- ]id\s+(?:button|control)|copy\s+(?:button|control))\b`)
	repeatedClicksRe         = regexp.MustCompile(`(?i)\b(?:repeated|rapid|multiple)\s+clicks?\b`)
	inFlightWordRe           = regexp.MustCompile(`(?i)\b(?:in[- ]flight|pending|before\s+(?:await|the\s+(?:first\s+)?(?:copy|write)\s+completes?)|immediately\s+(?:on|after)\s+(?:tap|press|click)|at\s+the\s+start\s+of\s+(?:copy|write))\b`)
	guardVerbRe              = regexp.MustCompile(`(?i)\b(?:guard|disable|block|ignore|lock|prevent)\w*\b`)
	clipboardGetDataRe       = regexp.MustCompile(`(?i)\b(?:Clipboard\.)?getData\b`)
	copyOutcomeRe            = regexp.MustCompile(`(?i)\b(?:copy|clipboard|write|retry|error|fail)\b`)
	nullReturnRe             = regexp.MustCompile(`(?i)\b(?:null return|returns? null)\b`)
	clipboardSetDataRe       = regexp.MustCompile(`(?i)\bClipboard\.setData\b`)
	retryErrorFailRe         = regexp.MustCompile(`(?i)\b(?:retry|error|fail)\b`)
	dartCreateHelperRe       = regexp.MustCompile(`(?i)\b(?:create|define|implement|add)\s+_[A-Za-z]\w*`)
	dartInOwnerRe            = regexp.MustCompile(`(?i)\b(?:in|inside|under)\s+([\w./-]+\.dart):([A-Za-z_]\w*)\b`)
	dartClassSigRe           = regexp.MustCompile(`(?i)^\s*(?:(?:abstract|base|final|sealed)\s+)*\b(?:class|mixin|extension)\b`)
	copyFailureReqRe         = regexp.MustCompile(`(?i)\b(?:fail|failure|error)\b`)
	copyWriteEventRe         = regexp.MustCompile(`(?i)\b(?:Clipboard\.setData|clipboard(?:\s+write|\s+access)?)\b`)
	copyFailEventRe          = regexp.MustCompile(`(?i)\b(?:fail(?:s|ed|ure)?|throw(?:s|n)?|reject(?:s|ed)?|error|denied)\b`)
	copyRetryOutcomeRe       = regexp.MustCompile(`(?i)\b(?:retry(?:able)?|error|failure)\b`)
	preserveWordRe           = regexp.MustCompile(`(?i)\bpreserv\w*\b`)
	orderNavWordRe           = regexp.MustCompile(`(?i)\border navigation\b`)
	statusActionsWordRe      = regexp.MustCompile(`(?i)\bstatus actions?\b`)
	navWhenActionRe          = regexp.MustCompile(`(?i)\b(?:tap|click|open|select|navigat\w*)\b`)
	navWhenTargetRe          = regexp.MustCompile(`(?i)\b(?:order|detail|screen|page|route)\b`)
	navThenDestRe            = regexp.MustCompile(`(?i)\b(?:navigat\w*|opens?|displays?|routes?|screen|page)\b`)
	statusWhenRe             = regexp.MustCompile(`(?i)\b(?:fulfill\w*|deliver\w*|status action)\b`)
	statusThenRe             = regexp.MustCompile(`(?i)\b(?:status|fulfill\w*|deliver\w*|transition|result)\b`)
)

func claimFields(item TraceItem) []string {
	var out []string
	if item.Design != "" {
		out = append(out, item.Design)
	}
	out = append(out, item.Actions...)
	for _, s := range item.ExistingSymbols {
		if s.Action != "" {
			out = append(out, s.Action)
		}
	}
	out = append(out, item.Limitations...)
	return out
}

func splitRegexp2(re *regexp2.Regexp, s string) []string {
	runes := []rune(s)
	var parts []string
	last := 0
	m, _ := re.FindStringMatch(s)
	for m != nil {
		parts = append(parts, string(runes[last:m.Index]))
		last = m.Index + m.Length
		m, _ = re.FindNextMatch(m)
	}
	parts = append(parts, string(runes[last:]))
	return parts
}

func AssertAuthorizationProvenance(items []TraceItem, evidence *SnapshotEvidence) error {
	if evidence == nil {
		return nil
	}
	if err := AssertClientBoundaryPlacement(items, evidence); err != nil {
		return err
	}
	if len(evidence.Authorization) > 0 {
		allVerified := true
		for _, row := range evidence.Authorization {
			if row.RuntimeEnforcement != "verified" {
				allVerified = false
				break
			}
		}
		if allVerified {
			return nil
		}
	}
	for _, item := range items {
		for _, field := range claimFields(item) {
			for _, sentence := range splitRegexp2(authSentenceSplitRe, field) {
				matched := false
				for _, pat := range authAssertionRes {
					if pat.MatchString(sentence) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				if normativeBoundaryRe.MatchString(sentence) && !assumedFactRe.MatchString(sentence) && !clientMechRe.MatchString(sentence) && !mixedClientSubjectRe.MatchString(sentence) {
					continue
				}
				if inspectionOnlyRe.MatchString(field) && !inspectionDisqualRe.MatchString(field) {
					continue
				}
				if negConditionalRe.MatchString(sentence) && !conjRe.MatchString(sentence) {
					continue
				}
				if !conjAltRe.MatchString(sentence) && narrowDenialRe.MatchString(sentence) {
					continue
				}
				if doNotAssumeRe.MatchString(sentence) {
					continue
				}
				if unverifiedQualRe.MatchString(sentence) && !assumeWordRe.MatchString(sentence) {
					continue
				}
				if proposedBoundaryRe.MatchString(sentence) {
					continue
				}
				if !clientSelRe.MatchString(sentence) && verifyPrefixRe.MatchString(sentence) {
					continue
				}
				return fmt.Errorf("%s: unsupported authorization assertion in design. Runtime enforcement is unverified. Query selection chooses records; it does not establish who is allowed to request them. Describe observed filtering separately, and plan inspection of the server-side access boundary plus unauthorized/forged-identifier tests. Do not assert that filters, a fetch method or authored policies already prove access protection.", item.ID)
			}
		}
	}
	return nil
}

func AssertClientBoundaryPlacement(items []TraceItem, evidence *SnapshotEvidence) error {
	if evidence == nil {
		return nil
	}
	hasFlutter := false
	for _, c := range evidence.APIContracts {
		if strings.HasPrefix(c.Path, "package:flutter/") {
			hasFlutter = true
			break
		}
	}
	if !hasFlutter {
		return nil
	}
	nameSet := map[string]bool{}
	var names []string
	for _, s := range evidence.Symbols {
		if dartLibPathRe.MatchString(s.Path) && fromLiteralRe.MatchString(s.Body) && s.Name != "" && !nameSet[s.Name] {
			nameSet[s.Name] = true
			names = append(names, s.Name)
		}
	}
	for _, w := range evidence.SourceWindows {
		body := w.Body
		if w.Encoding != "" {
			if dec, err := indexer.DecodeSourceWindow(indexer.EncodedSourceWindow{Body: w.Body, Encoding: w.Encoding, RemovedIndent: w.RemovedIndent, IndentedLines: w.IndentedLines, RawBodySha256: w.RawBodySha256}); err == nil {
				body = dec
			}
		}
		nm := w.Name
		if nm == "" {
			nm = w.Caller
		}
		if dartLibPathRe.MatchString(w.Path) && fromLiteralRe.MatchString(body) && nm != "" && !nameSet[nm] {
			nameSet[nm] = true
			names = append(names, nm)
		}
	}
	for _, item := range items {
		for _, field := range claimFields(item) {
			for _, name := range names {
				pat := regexp.MustCompile(`(?i)\b(?:insert|add|implement|enforce)\b[^.;\n]{0,80}\b(?:server[- ]side|backend|RLS)\b[^.;\n]{0,100}\b(?:in|inside|within)\s+` + regexp.QuoteMeta(name) + `\b`)
				if pat.MatchString(field) {
					return fmt.Errorf("%s: a server authorization boundary cannot be placed inside captured Flutter client query %s. Preserve that calling surface; discover and inspect the actual relation-owned backend policy or handler before conditional adaptation. Do not invent a tenant column or HTTP response contract in a client method.", item.ID, name)
				}
			}
		}
	}
	return nil
}

func RequiresAccessBoundary(req model.Requirement) bool {
	return reqAccessBoundaryRe.MatchString(req.Text)
}

func HasAdversarialAccessInput(sc Scenario) bool {
	input := sc.Given + " " + sc.When
	if advInput1Re.MatchString(input) || advInput2Re.MatchString(input) || advInput3Re.MatchString(input) {
		return true
	}
	perm := advPermittedRe.FindStringSubmatch(sc.Given)
	req := advRequestedRe.FindStringSubmatch(sc.When)
	if perm != nil && req != nil {
		pVal := perm[1]
		if pVal == "" {
			pVal = perm[2]
		}
		return !strings.EqualFold(pVal, req[1])
	}
	return false
}

func HasAccessDenial(sc Scenario) bool {
	leaked := func(val string, externalOnly bool) bool {
		for _, loc := range leakRe.FindAllStringSubmatchIndex(val, -1) {
			if leakNegPrefixRe.MatchString(strings.ToLower(val[:loc[0]])) {
				continue
			}
			verb := strings.ToLower(val[loc[2]:loc[3]])
			rem := val[loc[0]:]
			if idx := strings.IndexAny(rem, ".;"); idx >= 0 {
				rem = rem[:idx]
			}
			if !externalOnly || strings.HasPrefix(verb, "expose") || strings.HasPrefix(verb, "leak") || leakToCallerRe.MatchString(rem) {
				return true
			}
		}
		return false
	}
	if leaked(sc.Then, false) || leaked(sc.When, true) {
		return false
	}
	if leakWhenNoCheck1Re.MatchString(sc.When) || leakWhenNoCheck2Re.MatchString(sc.When) {
		return false
	}
	if mustRejectRe.MatchString(sc.Then) {
		return false
	}
	if backendEnfWhenRe.MatchString(sc.When) && !attemptVerbRe.MatchString(sc.When) {
		return false
	}
	return denialOutcome1Re.MatchString(sc.Then) || denialOutcome2Re.MatchString(sc.Then)
}

func HasBackendAccessAttempt(sc Scenario) bool {
	event := sc.When
	if localUiEventRe.MatchString(event) {
		return false
	}
	hasTarget := backendBoundaryRe.MatchString(event) ||
		(directTransportRe.MatchString(event) && backendBoundaryRe.MatchString(sc.Given)) ||
		directSelectRe.MatchString(event)
	return hasTarget && backendAttemptVerbRe.MatchString(event)
}

func HasBoundaryInspection(action string) bool {
	for _, clause := range boundarySplitRe.Split(action, -1) {
		if boundaryNegRe.MatchString(clause) {
			continue
		}
		loc := boundaryInspectObjRe.FindStringIndex(clause)
		if loc == nil {
			continue
		}
		before := clause[:loc[0]]
		after := clause[loc[1]:]
		okBefore, _ := boundaryBeforeVerbRe.MatchString(before)
		if okBefore || boundaryAfterVerbRe.MatchString(after) {
			return true
		}
	}
	return false
}

func AssertAccessBoundaryPlan(item TraceItem, req model.Requirement) error {
	if !RequiresAccessBoundary(req) {
		return nil
	}
	actions := append([]string{}, item.Actions...)
	for _, s := range item.ExistingSymbols {
		if s.Action != "" {
			actions = append(actions, s.Action)
		}
	}
	boundary := false
	for _, a := range actions {
		if HasBoundaryInspection(a) {
			boundary = true
			break
		}
	}
	negative := false
	for _, sc := range item.Scenarios {
		if HasAdversarialAccessInput(sc) && HasBackendAccessAttempt(sc) && HasAccessDenial(sc) {
			negative = true
			break
		}
	}
	if !boundary || !negative {
		return fmt.Errorf("%s: access-preservation requires a concrete action at the actual server-side authorization boundary and an observable rejection scenario for an unauthenticated, unauthorized or forged-identifier request. Client filter alignment and ordinary authorized-account tests do not cover this requirement. Unknown policy ownership must remain a verification limitation, not an assumed guarantee.", item.ID)
	}
	return nil
}

func AssertPlanCoherence(items []TraceItem, request string) error {
	edits := map[string]string{}
	type prohibition struct{ key, id, name string }
	var prohibitions []prohibition

	for _, item := range items {
		for _, claim := range item.ExistingSymbols {
			kb, _ := json.Marshal([]string{claim.FileID, claim.Name})
			key := string(kb)
			if modifyActionRe.MatchString(claim.Action) {
				edits[key] = item.ID
			}
			esc := regexp.QuoteMeta(claim.Name)
			prohibRe := regexp.MustCompile(`(?i)\b(?:do not|don't|never)\s+modify\s+(?:the\s+)?` + esc + `(?:\s+(?:method|function|component|class))?\b|\b(?:keep|leave)\s+(?:the\s+)?` + esc + `(?:\s+(?:method|function|component|class))?\s+(?:unchanged|unmodified|as[- ]is)\b`)
			if prohibRe.MatchString(claim.Action) {
				prohibitions = append(prohibitions, prohibition{key, item.ID, claim.Name})
			}
		}
	}
	for _, p := range prohibitions {
		if editor, ok := edits[p.key]; ok {
			return fmt.Errorf("%s: contradictory ownership for %s: one action forbids modifying this indexed symbol while %s modifies it. Preserve existing behavior without prohibiting the requested addition.", p.id, p.name, editor)
		}
	}

	type helperOwner struct {
		id      string
		fileIDs []string
	}
	proposedHelpers := map[string]helperOwner{}
	for _, item := range items {
		for _, action := range item.Actions {
			for _, m := range proposedHelperRe.FindAllStringSubmatch(action, -1) {
				name := m[1]
				if prev, ok := proposedHelpers[name]; ok && prev.id != item.ID {
					sharedFile := false
					for _, fid := range item.FileIDs {
						for _, pf := range prev.fileIDs {
							if fid == pf {
								sharedFile = true
								break
							}
						}
					}
					if sharedFile {
						return fmt.Errorf("%s: duplicate proposed helper %s; %s already owns its implementation in the same indexed file. Reference that one helper instead of recreating it.", item.ID, name, prev.id)
					}
				}
				proposedHelpers[name] = helperOwner{id: item.ID, fileIDs: item.FileIDs}
			}
		}
	}

	if !copyWordRe.MatchString(request) || copyReadbackRe.MatchString(request) {
		return nil
	}
	buttonOwners := map[string]string{}
	for _, item := range items {
		for _, claim := range item.ExistingSymbols {
			if !modifyActionRe.MatchString(claim.Action) {
				continue
			}
			hasBtn := false
			for _, part := range regexp.MustCompile(`[.;\n]`).Split(claim.Action, -1) {
				if insertVerbRe.MatchString(part) && copyBtnRe.MatchString(part) {
					hasBtn = true
					break
				}
			}
			if !hasBtn {
				continue
			}
			kb, _ := json.Marshal([]string{claim.FileID, claim.Name})
			key := string(kb)
			if first, ok := buttonOwners[key]; ok && first != item.ID {
				return fmt.Errorf("%s: duplicate copy-button introduction in %s; %s already owns insertion of this control. Reuse that one button and describe only this requirement's distinct behavior or verification.", item.ID, claim.Name, first)
			}
			buttonOwners[key] = item.ID
		}
	}
	if repeatedClicksRe.MatchString(request) {
		inFlight := false
		for _, item := range items {
			for _, v := range item.Actions {
				if inFlightWordRe.MatchString(v) && guardVerbRe.MatchString(v) {
					inFlight = true
					break
				}
			}
			for _, s := range item.ExistingSymbols {
				if inFlightWordRe.MatchString(s.Action) && guardVerbRe.MatchString(s.Action) {
					inFlight = true
					break
				}
			}
		}
		if !inFlight {
			return fmt.Errorf("Repeated copy clicks need an explicit in-flight guard from the first press until Clipboard.setData settles. Disabling only after success cannot prevent a second pending write.")
		}
	}
	for _, item := range items {
		for _, sc := range item.Scenarios {
			if clipboardGetDataRe.MatchString(sc.When) && copyOutcomeRe.MatchString(sc.Then) {
				return fmt.Errorf("%s: Clipboard.getData reads clipboard contents; its null result does not prove that Clipboard.setData failed, even when listed as an alternative to a setData error. Exercise only the write operation's rejected or failed completion for a copy-failure acceptance case.", item.ID)
			}
			if nullReturnRe.MatchString(sc.When) && clipboardSetDataRe.MatchString(sc.Given+" "+sc.When) && retryErrorFailRe.MatchString(sc.Then) {
				return fmt.Errorf("%s: Clipboard.setData returns Future<void>; null completion is not a separate failure signal. Exercise a rejected or throwing write for retryable failure.", item.ID)
			}
		}
	}
	return nil
}

func AssertDartHelperPlacement(items []TraceItem, catalog []model.CatalogFile) error {
	byPath := map[string]model.CatalogFile{}
	for _, f := range catalog {
		byPath[f.Path] = f
	}
	for _, item := range items {
		for _, action := range item.Actions {
			if !dartCreateHelperRe.MatchString(action) {
				continue
			}
			m := dartInOwnerRe.FindStringSubmatch(action)
			if m == nil {
				continue
			}
			f, ok := byPath[m[1]]
			if !ok {
				continue
			}
			for _, s := range f.Symbols {
				if s.Name == m[2] && !dartClassSigRe.MatchString(s.Signature) {
					return fmt.Errorf("%s: a proposed Dart helper cannot be declared inside %s:%s, which is an indexed getter or method. Name the enclosing State/class owner and keep the helper as its member.", item.ID, m[1], m[2])
				}
			}
		}
	}
	return nil
}

func AssertCopyFailureScenario(item TraceItem, req model.Requirement) error {
	if !copyWordRe.MatchString(req.Text) || !copyFailureReqRe.MatchString(req.Text) {
		return nil
	}
	for _, sc := range item.Scenarios {
		ev := sc.Given + " " + sc.When
		if copyWriteEventRe.MatchString(ev) && copyFailEventRe.MatchString(ev) && copyRetryOutcomeRe.MatchString(sc.Then) {
			return nil
		}
	}
	return fmt.Errorf("%s: this requirement requests clipboard failure handling, but its own acceptance scenarios do not exercise a failed clipboard write with a retryable error outcome.", item.ID)
}

func AssertPreservationScenarios(item TraceItem, req model.Requirement) error {
	if !preserveWordRe.MatchString(req.Text) || !orderNavWordRe.MatchString(req.Text) || !statusActionsWordRe.MatchString(req.Text) {
		return nil
	}
	hasNav := false
	hasStatus := false
	for _, sc := range item.Scenarios {
		if navWhenActionRe.MatchString(sc.When) && navWhenTargetRe.MatchString(sc.When) && navThenDestRe.MatchString(sc.Then) {
			hasNav = true
		}
		if statusWhenRe.MatchString(sc.When) && statusThenRe.MatchString(sc.Then) {
			hasStatus = true
		}
	}
	if !hasNav {
		return fmt.Errorf("%s: preserving navigation needs an acceptance scenario that exercises the existing user navigation and observes its destination.", item.ID)
	}
	if !hasStatus {
		return fmt.Errorf("%s: preserving status actions needs an acceptance scenario that exercises an existing status action and observes its result.", item.ID)
	}
	return nil
}

func AssertSourceAvailabilityProvenance(items []TraceItem, evidence *SnapshotEvidence, catalog []model.CatalogFile) error {
	if evidence == nil {
		return nil
	}
	for _, item := range items {
		for _, owner := range evidence.SourcePresence {
			fileID := owner.FileID
			if fileID == "" {
				for _, f := range catalog {
					if f.Path == owner.Path {
						fileID = f.ID
						break
					}
				}
			}
			if fileID != "" {
				found := false
				for _, id := range item.FileIDs {
					if id == fileID {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			for _, name := range owner.Names {
				hasComplete := false
				for _, sym := range evidence.Symbols {
					if sym.Name == name && sym.Completeness == "complete-symbol" &&
						((owner.Path != "" && sym.Path == owner.Path) || (fileID != "" && sym.FileID == fileID)) {
						hasComplete = true
						break
					}
				}
				if hasComplete {
					continue
				}
				esc := regexp.QuoteMeta(name)
				absenceRe := regexp.MustCompile(`(?i)\bmissing\s+(?:the\s+)?` + esc + `\b(?:\s+implementation)?|\b` + esc + `\b\s+(?:implementation\s+)?(?:is\s+)?(?:missing|absent|not implemented|does not exist)|\bno\s+implementation\s+(?:of|for)\s+` + esc + `\b`)
				partialAbsRe := regexp.MustCompile(`(?i)` + esc + `[^.;\n]{0,200}(?:partially implemented|(?:prefix.only|partial (?:source|code))[^.;\n]{0,120}(?:lacks? (?:implementation|logic|code)|missing (?:implementation|logic|code)))`)
				for _, field := range claimFields(item) {
					if absenceRe.MatchString(field) || partialAbsRe.MatchString(field) {
						label := owner.Path
						if label == "" {
							label = fileID
						}
						return fmt.Errorf("%s: %s has an indexed declaration in %s; it is not a missing implementation merely because its body was omitted. Prefix-only describes retrieval coverage, not partially implemented code. Describe the captured body as unknown and inspect the same snapshot before proposing replacement work.", item.ID, name, label)
					}
				}
			}
		}
	}
	return nil
}
