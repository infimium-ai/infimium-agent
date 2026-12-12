package contracts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
	"gopkg.in/yaml.v3"
)

type ContractFinding struct {
	Severity  string                   `json:"severity"`
	Pointer   string                   `json:"pointer"`
	Message   string                   `json:"message"`
	Path      string                   `json:"path,omitempty"`
	Consumers []model.ContractConsumer `json:"consumers,omitempty"`
}

type ContractInspection struct {
	State      string            `json:"state"`
	Findings   []ContractFinding `json:"findings"`
	Limitation string            `json:"limitation,omitempty"`
	Scope      string            `json:"scope,omitempty"`
}

var openAPI30Re = regexp.MustCompile(`^3\.0\.`)

var supportedSchemaKeys = map[string]bool{
	"type": true, "properties": true, "required": true, "items": true, "enum": true,
	"description": true, "title": true, "example": true, "examples": true, "default": true,
	"$id": true, "$schema": true, "$ref": true, "additionalProperties": true,
}

func readDocument(root, relPath string) (map[string]any, error) {
	file, err := filepath.EvalSymlinks(filepath.Join(root, relPath))
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(file)
	if err != nil || !util.Within(root, file) || st.Size() > 200000 {
		return nil, errors.New("Contract file outside project or above 200 KB.")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var val any
	if strings.HasSuffix(relPath, ".json") {
		if err := json.Unmarshal(raw, &val); err != nil {
			return nil, err
		}
	} else {
		if err := yaml.Unmarshal(raw, &val); err != nil {
			return nil, err
		}
	}
	obj, ok := normalizeYAMLValue(val).(map[string]any)
	if !ok || obj == nil {
		return nil, errors.New("Contract must be an object.")
	}
	return obj, nil
}

func normalizeYAMLValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeYAMLValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeYAMLValue(val)
		}
		return out
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return v
	}
}

func CaptureContracts(m *model.Map, projects []string) (*model.ContractBaseline, error) {
	if len(projects) == 0 {
		projects = []string{m.Project}
	}
	var specs []model.ContractAPI
	if m.VerificationContract != nil {
		specs = m.VerificationContract.APIs
	}
	artifacts := make([]model.ContractArtifact, 0, len(specs))
	for _, spec := range specs {
		for _, consumer := range spec.Consumers {
			root, err1 := filepath.EvalSymlinks(consumer.Project)
			file, err2 := filepath.EvalSymlinks(filepath.Join(root, consumer.Path))
			if err1 != nil || err2 != nil || !slices.Contains(projects, root) || !util.Within(root, file) {
				return nil, errors.New("Contract consumer must be inside a registered workspace project.")
			}
		}
		doc, err := readDocument(m.Project, spec.Path)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, model.ContractArtifact{
			Path:      spec.Path,
			Kind:      spec.Kind,
			Consumers: spec.Consumers,
			Document:  doc,
		})
	}
	return &model.ContractBaseline{
		CapturedAt: time.Now().UnixMilli(),
		Artifacts:  artifacts,
	}, nil
}

func jsonEqual(a, b any) bool {
	ba, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ba) == string(bb)
}

func resolveRef(doc map[string]any, val any) (any, error) {
	seen := map[string]bool{}
	for {
		m, ok := val.(map[string]any)
		if !ok || m == nil {
			return val, nil
		}
		rawRef, hasRef := m["$ref"]
		if !hasRef || rawRef == nil {
			return val, nil
		}
		ref, ok := rawRef.(string)
		if !ok || !strings.HasPrefix(ref, "#/") || seen[ref] {
			return nil, errors.New("External or recursive reference is not resolved.")
		}
		seen[ref] = true
		var cur any = doc
		for _, seg := range strings.Split(ref[2:], "/") {
			k := strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
			cm, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = cm[k]
		}
		if cur == nil {
			return nil, errors.New("Unresolved contract reference.")
		}
		val = cur
	}
}

func CompareContract(before, after map[string]any, kind string) []ContractFinding {
	findings := []ContractFinding{}
	emit := func(severity, pointer, message string) {
		findings = append(findings, ContractFinding{Severity: severity, Pointer: pointer, Message: message})
	}

	var compareSchema func(oldVal, newVal any, pointer, direction string, depth int)
	compareSchema = func(oldVal, newVal any, pointer, direction string, depth int) {
		if depth > 20 {
			emit("unknown", pointer, "Schema nesting exceeds comparison limit.")
			return
		}
		ra, errA := resolveRef(before, oldVal)
		rb, errB := resolveRef(after, newVal)
		if errA != nil {
			emit("unknown", pointer, errA.Error())
			return
		}
		if errB != nil {
			emit("unknown", pointer, errB.Error())
			return
		}
		a, okA := ra.(map[string]any)
		b, okB := rb.(map[string]any)
		if !okA || !okB || a == nil || b == nil {
			emit("unknown", pointer, "Unsupported or missing schema.")
			return
		}
		if !jsonEqual(a["default"], b["default"]) {
			emit("unknown", pointer+"/default", "Default behavior changed; consumer review required.")
		}
		keySeen := map[string]bool{}
		for k := range a {
			keySeen[k] = true
		}
		for k := range b {
			keySeen[k] = true
		}
		for k := range keySeen {
			if !supportedSchemaKeys[k] {
				emit("unknown", pointer+"/"+k, "Unsupported constraint requires review.")
			}
		}
		_, aTypeArr := a["type"].([]any)
		_, bTypeArr := b["type"].([]any)
		if aTypeArr || bTypeArr {
			emit("unknown", pointer, "Union types require review.")
		} else if a["type"] != b["type"] {
			emit("breaking", pointer+"/type", "Schema type changed.")
		}

		ar, okAr := toStringSlice(a["required"])
		br, okBr := toStringSlice(b["required"])
		if !okAr || !okBr {
			emit("unknown", pointer, "Invalid required field list.")
			return
		}
		if direction == "request" {
			for _, name := range br {
				if !slices.Contains(ar, name) {
					emit("breaking", pointer+"/required/"+name, "New required input.")
				}
			}
		}
		if direction == "response" {
			for _, name := range ar {
				if !slices.Contains(br, name) {
					emit("breaking", pointer+"/required/"+name, "Previously guaranteed output is no longer required.")
				}
			}
		}

		aEnumRaw, hasAEnum := a["enum"]
		bEnumRaw, hasBEnum := b["enum"]
		if (hasAEnum && aEnumRaw != nil) || (hasBEnum && bEnumRaw != nil) {
			aEnum, okAE := aEnumRaw.([]any)
			bEnum, okBE := bEnumRaw.([]any)
			if (hasAEnum && aEnumRaw != nil && !okAE) || (hasBEnum && bEnumRaw != nil && !okBE) {
				emit("unknown", pointer, "Invalid enum.")
			} else if direction == "request" && okBE {
				narrowed := !okAE
				if okAE {
					for _, v := range aEnum {
						found := false
						for _, w := range bEnum {
							if jsonEqual(v, w) {
								found = true
								break
							}
						}
						if !found {
							narrowed = true
							break
						}
					}
				}
				if narrowed {
					emit("breaking", pointer+"/enum", "Accepted input values narrowed.")
				}
			} else if direction == "response" && okAE {
				widened := !okBE
				if okBE {
					for _, v := range bEnum {
						found := false
						for _, w := range aEnum {
							if jsonEqual(v, w) {
								found = true
								break
							}
						}
						if !found {
							widened = true
							break
						}
					}
				}
				if widened {
					emit("breaking", pointer+"/enum", "Output values widened beyond previous contract.")
				}
			}
		}

		aProps, _ := a["properties"].(map[string]any)
		bProps, _ := b["properties"].(map[string]any)
		aAddFalse := a["additionalProperties"] == false
		bAddFalse := b["additionalProperties"] == false
		for name, val := range aProps {
			next, exists := bProps[name]
			if !exists {
				sev := "unknown"
				if direction == "response" || bAddFalse {
					sev = "breaking"
				}
				emit(sev, pointer+"/properties/"+name, "Declared property removed.")
			} else {
				compareSchema(val, next, pointer+"/properties/"+name, direction, depth+1)
			}
		}
		for name := range bProps {
			if _, exists := aProps[name]; !exists {
				if direction == "response" && aAddFalse {
					emit("breaking", pointer+"/properties/"+name, "New output violates previous closed object.")
				}
				if direction == "request" && !aAddFalse {
					emit("unknown", pointer+"/properties/"+name, "New constraint on previously unconstrained input needs review.")
				}
			}
		}
		if direction == "request" && bAddFalse && !aAddFalse {
			emit("breaking", pointer+"/additionalProperties", "Previously accepted extra inputs are rejected.")
		}
		if direction == "response" && aAddFalse && !bAddFalse {
			emit("breaking", pointer+"/additionalProperties", "Outputs may now include fields forbidden by the previous schema.")
		}
		_, aAddObj := a["additionalProperties"].(map[string]any)
		_, bAddObj := b["additionalProperties"].(map[string]any)
		if aAddObj || bAddObj {
			emit("unknown", pointer+"/additionalProperties", "Schema-valued additionalProperties needs review.")
		}
		if a["items"] != nil || b["items"] != nil {
			compareSchema(a["items"], b["items"], pointer+"/items", direction, depth+1)
		}
	}

	if kind == "json-schema" {
		compareSchema(before, after, "#", "response", 0)
		compareSchema(before, after, "#", "request", 0)
		return findings
	}

	bVer, _ := before["openapi"].(string)
	aVer, _ := after["openapi"].(string)
	if !openAPI30Re.MatchString(bVer) || !openAPI30Re.MatchString(aVer) {
		emit("unknown", "#", "Only OpenAPI 3.0 contracts are currently compared.")
		return findings
	}
	bPaths, okBP := before["paths"].(map[string]any)
	aPaths, okAP := after["paths"].(map[string]any)
	if !okBP || !okAP || bPaths == nil || aPaths == nil {
		emit("unknown", "#/paths", "Missing or invalid paths object.")
		return findings
	}
	if !jsonEqual(before["servers"], after["servers"]) {
		emit("unknown", "#/servers", "Server URLs changed; client configuration needs review.")
	}

	if bComps, ok := before["components"].(map[string]any); ok {
		if bSchemas, ok := bComps["schemas"].(map[string]any); ok {
			var aSchemas map[string]any
			if aComps, ok := after["components"].(map[string]any); ok {
				aSchemas, _ = aComps["schemas"].(map[string]any)
			}
			for name, val := range bSchemas {
				next := aSchemas[name]
				if next == nil {
					emit("breaking", "#/components/schemas/"+name, "Exported schema removed.")
				} else if !jsonEqual(val, next) {
					compareSchema(val, next, "#/components/schemas/"+name, "request", 0)
					compareSchema(val, next, "#/components/schemas/"+name, "response", 0)
				}
			}
		}
	}

	for pathKey, rawItem := range bPaths {
		item, _ := rawItem.(map[string]any)
		afterItem, _ := aPaths[pathKey].(map[string]any)
		if (item != nil && item["$ref"] != nil) || (afterItem != nil && afterItem["$ref"] != nil) {
			emit("unknown", "#/paths/"+pathKey, "Referenced path items require review.")
		}
		if item == nil {
			continue
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"} {
			prevOp, ok := item[method].(map[string]any)
			if !ok || prevOp == nil {
				continue
			}
			pointer := "#/paths/" + pathKey + "/" + method
			nextOp, _ := afterItem[method].(map[string]any)
			if nextOp == nil {
				emit("breaking", pointer, "Endpoint removed.")
				continue
			}
			if prevOp["callbacks"] != nil || nextOp["callbacks"] != nil {
				emit("unknown", pointer+"/callbacks", "Callback compatibility is not verified.")
			}
			prevSec := prevOp["security"]
			if prevSec == nil {
				prevSec = before["security"]
			}
			nextSec := nextOp["security"]
			if nextSec == nil {
				nextSec = after["security"]
			}
			if !jsonEqual(prevSec, nextSec) {
				emit("unknown", pointer+"/security", "Authentication contract changed.")
			}

			oldParams := concatSlice(item["parameters"], prevOp["parameters"])
			newParams := concatSlice(afterItem["parameters"], nextOp["parameters"])
			resolvedOld, err1 := resolveParamSlice(before, oldParams)
			resolvedNew, err2 := resolveParamSlice(after, newParams)
			if err1 != nil {
				emit("unknown", pointer+"/parameters", err1.Error())
			} else if err2 != nil {
				emit("unknown", pointer+"/parameters", err2.Error())
			} else {
				for _, old := range resolvedOld {
					found := false
					for _, p := range resolvedNew {
						if p["name"] == old["name"] && p["in"] == old["in"] {
							found = true
							break
						}
					}
					if !found {
						name, _ := old["name"].(string)
						emit("unknown", pointer+"/parameters/"+name, "Previously declared parameter removed.")
					}
				}
				for _, p := range resolvedNew {
					name, _ := p["name"].(string)
					var old map[string]any
					for _, candidate := range resolvedOld {
						if candidate["name"] == p["name"] && candidate["in"] == p["in"] {
							old = candidate
							break
						}
					}
					pReq, _ := p["required"].(bool)
					if old == nil {
						if pReq {
							emit("breaking", pointer+"/parameters/"+name, "New required request parameter.")
						}
					} else {
						oldReq, _ := old["required"].(bool)
						if !oldReq && pReq {
							emit("breaking", pointer+"/parameters/"+name, "Optional parameter became required.")
						}
						if old["schema"] != nil || p["schema"] != nil {
							compareSchema(old["schema"], p["schema"], pointer+"/parameters/"+name, "request", 0)
						}
					}
				}
			}

			oldBodyRaw, errOB := resolveRef(before, prevOp["requestBody"])
			newBodyRaw, errNB := resolveRef(after, nextOp["requestBody"])
			if errOB != nil {
				emit("unknown", pointer, errOB.Error())
				continue
			}
			if errNB != nil {
				emit("unknown", pointer, errNB.Error())
				continue
			}
			oldBody, _ := oldBodyRaw.(map[string]any)
			newBody, _ := newBodyRaw.(map[string]any)
			nbReq, _ := newBody["required"].(bool)
			obReq, _ := oldBody["required"].(bool)
			if nbReq && !obReq {
				emit("breaking", pointer+"/requestBody", "Request body became required.")
			}
			if oldBody != nil {
				oldContent, _ := oldBody["content"].(map[string]any)
				var newContent map[string]any
				if newBody != nil {
					newContent, _ = newBody["content"].(map[string]any)
				}
				for mime, rawB := range oldContent {
					bMap, _ := rawB.(map[string]any)
					nMap, _ := newContent[mime].(map[string]any)
					if nMap == nil {
						emit("breaking", pointer+"/requestBody/"+mime, "Request media type removed.")
					} else {
						compareSchema(bMap["schema"], nMap["schema"], pointer+"/requestBody/"+mime, "request", 0)
					}
				}
			}

			prevResps, _ := prevOp["responses"].(map[string]any)
			nextResps, _ := nextOp["responses"].(map[string]any)
			for status, rawResp := range prevResps {
				rawNewResp := nextResps[status]
				if rawNewResp == nil {
					emit("breaking", pointer+"/responses/"+status, "Response status removed.")
					continue
				}
				oldR, err1 := resolveRef(before, rawResp)
				curR, err2 := resolveRef(after, rawNewResp)
				if err1 != nil {
					emit("unknown", pointer, err1.Error())
					continue
				}
				if err2 != nil {
					emit("unknown", pointer, err2.Error())
					continue
				}
				oldMap, _ := oldR.(map[string]any)
				curMap, _ := curR.(map[string]any)
				if oldMap["headers"] != nil || curMap["headers"] != nil || oldMap["links"] != nil || curMap["links"] != nil {
					emit("unknown", pointer+"/responses/"+status, "Response headers or links require compatibility review.")
				}
				oldCont, _ := oldMap["content"].(map[string]any)
				curCont, _ := curMap["content"].(map[string]any)
				for mime, rawB := range oldCont {
					bMap, _ := rawB.(map[string]any)
					nMap, _ := curCont[mime].(map[string]any)
					if nMap == nil {
						emit("breaking", pointer+"/responses/"+status+"/"+mime, "Response media type removed.")
					} else {
						compareSchema(bMap["schema"], nMap["schema"], pointer+"/responses/"+status+"/"+mime, "response", 0)
					}
				}
			}
			for status := range nextResps {
				if prevResps[status] == nil {
					emit("unknown", pointer+"/responses/"+status, "New response status requires consumer review.")
				}
			}
		}
	}
	return findings
}

func InspectContracts(m *model.Map) ContractInspection {
	if m.ContractBaseline == nil || len(m.ContractBaseline.Artifacts) == 0 {
		return ContractInspection{
			State:      "unknown",
			Findings:   []ContractFinding{},
			Limitation: "No approved API/schema baseline. No compatibility claim is made.",
		}
	}
	findings := []ContractFinding{}
	for _, art := range m.ContractBaseline.Artifacts {
		consumers := art.Consumers
		if consumers == nil {
			consumers = []model.ContractConsumer{}
		}
		afterDoc, err := readDocument(m.Project, art.Path)
		if err != nil {
			findings = append(findings, ContractFinding{
				Severity:  "unknown",
				Path:      art.Path,
				Pointer:   "#",
				Message:   err.Error(),
				Consumers: consumers,
			})
			continue
		}
		for _, f := range CompareContract(art.Document, afterDoc, art.Kind) {
			f.Path = art.Path
			f.Consumers = consumers
			findings = append(findings, f)
		}
	}
	state := "compatible-with-supported-rules"
	for _, f := range findings {
		if f.Severity == "breaking" {
			state = "breaking"
			break
		}
	}
	if state != "breaking" && len(findings) > 0 {
		state = "review-required"
	}
	return ContractInspection{
		State:    state,
		Findings: findings,
		Scope:    "Declared contract snapshots only; runtime behavior and undeclared consumers are not inferred.",
	}
}

func toStringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(arr))
	for i, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func concatSlice(a, b any) []any {
	var out []any
	if s, ok := a.([]any); ok {
		out = append(out, s...)
	}
	if s, ok := b.([]any); ok {
		out = append(out, s...)
	}
	return out
}

func resolveParamSlice(doc map[string]any, raw []any) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(raw))
	for _, p := range raw {
		rp, err := resolveRef(doc, p)
		if err != nil {
			return nil, err
		}
		if m, ok := rp.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}
