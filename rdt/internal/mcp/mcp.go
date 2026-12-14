package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/infimium-ai/infimium-agent/rdt/internal/server"
	"github.com/infimium-ai/infimium-agent/rdt/internal/service"
)

var taskIDRe = regexp.MustCompile(`^T\d+$`)

// ToolDefinition matches the MCP tools/list schema entry.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// ToolDefinitions returns the 3 Infimium Premium MCP tool definitions.
func ToolDefinitions() []ToolDefinition {
	strSchema := map[string]any{"type": "string"}
	arrOf := func(items map[string]any) map[string]any {
		return map[string]any{"type": "array", "items": items}
	}
	objOf := func(props map[string]any, required []string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{
			"type":                 "object",
			"properties":           props,
			"required":             required,
			"additionalProperties": false,
		}
	}

	planSchema := objOf(map[string]any{
		"requirements": arrOf(objOf(map[string]any{
			"id": strSchema, "text": strSchema, "acceptance": strSchema,
		}, []string{"id", "text", "acceptance"})),
		"design": objOf(map[string]any{
			"summary": strSchema, "decisions": arrOf(strSchema), "risks": arrOf(strSchema), "references": arrOf(strSchema),
		}, []string{"summary", "decisions", "risks", "references"}),
		"tasks": arrOf(objOf(map[string]any{
			"id": strSchema, "title": strSchema, "dependsOn": arrOf(strSchema), "requirements": arrOf(strSchema), "details": arrOf(strSchema),
		}, []string{"id", "title", "dependsOn", "requirements", "details"})),
	}, []string{"requirements", "tasks"})

	mapActions := []string{
		"list", "create", "update_request", "regenerate", "get", "refine",
		"approve", "handoff", "complete", "delete", "configure_verification",
		"sync_memory", "refine_prompt",
	}

	mapInputSchema := objOf(map[string]any{
		"action":        map[string]any{"type": "string", "enum": mapActions},
		"task":          strSchema,
		"clarification": strSchema,
		"id":            strSchema,
		"revision":      map[string]any{"type": "integer"},
		"taskId":        strSchema,
		"evidence":      strSchema,
		"plan":          planSchema,
		"confirmDelete": map[string]any{
			"type":        "boolean",
			"description": "Only true after explicit user confirmation to permanently delete this roadmap and its roadmap history. Project source, index and ordinary memory are not deleted; published handoff references are retracted.",
		},
		"publishMemory": map[string]any{
			"type":        "boolean",
			"description": "With handoff only, true after user consent to publish a compact roadmap reference into this project context. Does not overwrite normal memory or authorize code execution.",
		},
		"contract": objOf(map[string]any{
			"files":   arrOf(strSchema),
			"symbols": arrOf(objOf(map[string]any{"path": strSchema, "name": strSchema}, []string{"path", "name"})),
			"apis": arrOf(objOf(map[string]any{
				"path": strSchema,
				"kind": map[string]any{"type": "string", "enum": []string{"openapi", "json-schema"}},
				"consumers": arrOf(objOf(map[string]any{
					"project": strSchema, "path": strSchema,
				}, []string{"project", "path"})),
			}, []string{"path", "kind"})),
		}, []string{"files", "symbols"}),
		"guardrails": objOf(map[string]any{
			"maxFiles":       map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
			"forbiddenPaths": arrOf(strSchema),
		}, []string{"maxFiles", "forbiddenPaths"}),
		"project_path": strSchema,
	}, []string{"action"})

	return []ToolDefinition{
		{
			Name:        "graph_engineering",
			Description: "Retrieve project-scoped indexed symbols, snippets and dependency impact. Returns explicit ambiguity when relevance is insufficient.",
			InputSchema: objOf(map[string]any{
				"task":         strSchema,
				"maxNodes":     map[string]any{"type": "integer", "minimum": 1, "maximum": 40},
				"project_path": strSchema,
			}, []string{"task"}),
		},
		{
			Name:        "infimium_getmap",
			Description: "Read a compact overview of the selected project change plan. Use view=task and taskId for complete selected-task instructions, linked requirements, dependencies and indexed file pointers. Use view=full explicitly for the complete stored plan, project memory and traces, or host-agent planningHandoff. No plan content is deleted. If several maps exist, omit id to list choices. Does not execute or verify code.",
			InputSchema: objOf(map[string]any{
				"id":           strSchema,
				"view":         map[string]any{"type": "string", "enum": []string{"overview", "task", "full"}, "default": "overview"},
				"taskId":       strSchema,
				"project_path": strSchema,
			}, []string{}),
			Annotations: map[string]any{
				"readOnlyHint":    true,
				"destructiveHint": false,
				"openWorldHint":   false,
			},
		},
		{
			Name:        "infimium_map",
			Description: "Create or regenerate a project-grounded change plan, edit its request or clarification, refine Requirements/Design/Tasks, approve with user consent, prepare a task handoff, record reported completion, publish/sync a compact memory reference or delete with explicit confirmation. Revision is required for mutations. Current request and selected project context only; never substitute earlier goals. Planning validation remains mandatory. Security, Code Review, Test Suite and autonomous code execution are unavailable in this edition.",
			InputSchema: mapInputSchema,
		},
	}
}

type mapReadInput struct {
	ID     string
	View   string
	TaskID string
}

// ParseMapReadInput validates infimium_getmap read arguments (strict mode).
func ParseMapReadInput(raw map[string]any) (mapReadInput, error) {
	out := mapReadInput{View: "overview"}
	for k := range raw {
		if k != "id" && k != "view" && k != "taskId" {
			return out, fmt.Errorf("Unrecognized key: %s", k)
		}
	}
	if v, ok := raw["id"]; ok && v != nil {
		s, ok := v.(string)
		if !ok {
			return out, errors.New("id must be a UUID string.")
		}
		if _, err := uuid.Parse(s); err != nil {
			return out, errors.New("id must be a valid UUID.")
		}
		out.ID = s
	}
	if v, ok := raw["view"]; ok && v != nil {
		s, ok := v.(string)
		if !ok || (s != "overview" && s != "task" && s != "full") {
			return out, errors.New("view must be overview, task, or full.")
		}
		out.View = s
	}
	if v, ok := raw["taskId"]; ok && v != nil {
		s, ok := v.(string)
		if !ok || !taskIDRe.MatchString(s) {
			return out, errors.New("taskId must match ^T\\d+$.")
		}
		out.TaskID = s
	}
	if out.View == "task" && out.TaskID == "" {
		return out, errors.New("taskId is required for a task view.")
	}
	if out.TaskID != "" && out.View != "task" {
		return out, errors.New("Use view=task with taskId.")
	}
	return out, nil
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// HandleCallTool executes a single MCP tools/call invocation.
func HandleCallTool(ctx context.Context, backend server.Backend, name string, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	var result any
	var err error
	switch name {
	case "graph_engineering":
		result, err = backend.Graph(args)
	case "infimium_getmap":
		var projectPath string
		rest := make(map[string]any, len(args))
		for k, v := range args {
			if k == "project_path" {
				if s, ok := v.(string); ok {
					projectPath = s
				}
				continue
			}
			rest[k] = v
		}
		parsed, perr := ParseMapReadInput(rest)
		if perr != nil {
			err = perr
			break
		}
		getArgs := map[string]any{}
		if parsed.ID != "" {
			getArgs["id"] = parsed.ID
		}
		if projectPath != "" {
			getArgs["project_path"] = projectPath
		}
		rawMap, gerr := backend.GetMap(getArgs)
		if gerr != nil {
			err = gerr
			break
		}
		result, err = service.MapContext(rawMap, service.MapContextOptions{
			View:   parsed.View,
			TaskID: parsed.TaskID,
		})
	case "infimium_map":
		rawRes, derr := backend.Dispatch(ctx, args)
		if derr != nil {
			err = derr
			break
		}
		result, err = service.CompactMapResult(rawRes)
	default:
		err = errors.New("Unknown tool.")
	}

	if err != nil {
		return map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": err.Error()}},
		}
	}
	encoded, _ := json.Marshal(result)
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(encoded)}},
	}
}

// ServeStdio runs the newline-delimited JSON-RPC 2.0 MCP server on r/w until EOF or context cancellation.
func ServeStdio(ctx context.Context, backend server.Backend, r io.Reader, w io.Writer) error {
	defer backend.Close()
	reader := bufio.NewReaderSize(r, 1024*1024)
	enc := json.NewEncoder(w)

	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			resp := handleMessage(ctx, backend, []byte(trimmed))
			if resp != nil {
				if werr := enc.Encode(resp); werr != nil {
					return werr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// StartMCP launches the stdio MCP server using os.Stdin and os.Stdout.
func StartMCP(ctx context.Context, backend server.Backend) error {
	return ServeStdio(ctx, backend, os.Stdin, os.Stdout)
}

func handleMessage(ctx context.Context, backend server.Backend, raw []byte) *jsonRPCResponse {
	var req jsonRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "Parse error"},
		}
	}
	// Notifications have no id and expect no response.
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"

	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		proto := initParams.ProtocolVersion
		if proto == "" {
			proto = "2024-11-05"
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{
					"name":    "infimium-private-flagship",
					"version": "0.0.2",
				},
			},
		}

	case "notifications/initialized", "notifications/cancelled":
		return nil

	case "ping":
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": ToolDefinitions(),
			},
		}

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCError{Code: -32602, Message: "Invalid params"},
			}
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  HandleCallTool(ctx, backend, params.Name, params.Arguments),
		}

	default:
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: "Method not found: " + req.Method},
		}
	}
}
