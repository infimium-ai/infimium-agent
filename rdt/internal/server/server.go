package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/observability"
	"github.com/infimium-ai/infimium-agent/rdt/internal/service"
	"github.com/infimium-ai/infimium-agent/rdt/internal/trace"
)

var loopbackHostRe = regexp.MustCompile(`^127\.0\.0\.1:\d+$`)

// Backend abstracts single-project Service and multi-project WorkspaceService for HTTP and MCP servers.
type Backend interface {
	RootPath() string
	AccessController() *access.Controller
	ModelName() string
	IsWorkspace() bool
	Projects() ([]service.RegisteredProject, error)
	RegisterWorkspace(path string) ([]service.RegisteredProject, error)
	Graph(input map[string]any) (model.Graph, error)
	GetMap(input map[string]any) (any, error)
	Dispatch(ctx context.Context, input map[string]any) (any, error)
	Schedule(input map[string]any) (any, error)
	AccessRequest(input map[string]any) (*access.AccessRequestResult, error)
	Traces(input map[string]any) ([]trace.TraceRunRecord, error)
	Runtime(input map[string]any) (map[string]any, error)
	ProjectContext(input map[string]any) (map[string]any, error)
	Worktrees(input map[string]any) (any, error)
	Repositories() ([]map[string]any, error)
	StartRuntime()
	StopRuntime()
	RunDue(nowMs int64)
	Close()
}

// WorkspaceBackend wraps *service.WorkspaceService to satisfy Backend and observability.ServiceProvider.
type WorkspaceBackend struct {
	WS *service.WorkspaceService
}

func (b WorkspaceBackend) RootPath() string                               { return b.WS.Root }
func (b WorkspaceBackend) AccessController() *access.Controller           { return b.WS.Access }
func (b WorkspaceBackend) ModelName() string                              { return b.WS.Model }
func (b WorkspaceBackend) IsWorkspace() bool                              { return true }
func (b WorkspaceBackend) Projects() ([]service.RegisteredProject, error) { return b.WS.Projects() }
func (b WorkspaceBackend) RegisterWorkspace(path string) ([]service.RegisteredProject, error) {
	return b.WS.RegisterWorkspace(path)
}
func (b WorkspaceBackend) RegisteredProjectPaths() ([]string, error) {
	projs, err := b.WS.Projects()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(projs))
	for _, p := range projs {
		out = append(out, p.Project)
	}
	return out, nil
}
func (b WorkspaceBackend) Graph(input map[string]any) (model.Graph, error) { return b.WS.Graph(input) }
func (b WorkspaceBackend) GetMap(input map[string]any) (any, error)        { return b.WS.GetMap(input) }
func (b WorkspaceBackend) Dispatch(ctx context.Context, input map[string]any) (any, error) {
	return b.WS.Dispatch(ctx, input)
}
func (b WorkspaceBackend) Schedule(input map[string]any) (any, error) { return b.WS.Schedule(input) }
func (b WorkspaceBackend) AccessRequest(input map[string]any) (*access.AccessRequestResult, error) {
	return b.WS.AccessRequest(input)
}
func (b WorkspaceBackend) Traces(input map[string]any) ([]trace.TraceRunRecord, error) {
	return b.WS.Traces(input)
}
func (b WorkspaceBackend) Runtime(input map[string]any) (map[string]any, error) {
	return b.WS.Runtime(input)
}
func (b WorkspaceBackend) ProjectContext(input map[string]any) (map[string]any, error) {
	return b.WS.ProjectContext(input)
}
func (b WorkspaceBackend) Worktrees(input map[string]any) (any, error) { return b.WS.Worktrees(input) }
func (b WorkspaceBackend) Repositories() ([]map[string]any, error)     { return b.WS.Repositories() }
func (b WorkspaceBackend) StartRuntime()                               { b.WS.StartRuntime() }
func (b WorkspaceBackend) StopRuntime()                                { b.WS.StopRuntime() }
func (b WorkspaceBackend) RunDue(nowMs int64)                          { _ = b.WS.RunDue(nowMs) }
func (b WorkspaceBackend) Close()                                      { b.WS.Close() }

// SingleBackend wraps a single-project *service.Service to satisfy Backend and observability.ServiceProvider.
type SingleBackend struct {
	Svc *service.Service
}

func (b SingleBackend) RootPath() string                     { return b.Svc.Root }
func (b SingleBackend) AccessController() *access.Controller { return b.Svc.Access }
func (b SingleBackend) ModelName() string                    { return b.Svc.Model }
func (b SingleBackend) IsWorkspace() bool                    { return false }
func (b SingleBackend) Projects() ([]service.RegisteredProject, error) {
	return []service.RegisteredProject{{
		Workspace: b.Svc.Root,
		Project:   b.Svc.Root,
		Name:      filepath.Base(b.Svc.Root),
	}}, nil
}
func (b SingleBackend) RegisterWorkspace(string) ([]service.RegisteredProject, error) {
	return nil, errors.New("Workspace registration requires the Premium CLI.")
}
func (b SingleBackend) RegisteredProjectPaths() ([]string, error) {
	return []string{b.Svc.Root}, nil
}
func (b SingleBackend) Graph(input map[string]any) (model.Graph, error) { return b.Svc.Graph(input) }
func (b SingleBackend) GetMap(input map[string]any) (any, error)        { return b.Svc.GetMap(input) }
func (b SingleBackend) Dispatch(ctx context.Context, input map[string]any) (any, error) {
	return b.Svc.Dispatch(ctx, input)
}
func (b SingleBackend) Schedule(input map[string]any) (any, error) { return b.Svc.Schedule(input) }
func (b SingleBackend) AccessRequest(input map[string]any) (*access.AccessRequestResult, error) {
	return b.Svc.AccessRequest(input)
}
func (b SingleBackend) Traces(input map[string]any) ([]trace.TraceRunRecord, error) {
	id, _ := input["id"].(string)
	return b.Svc.Traces(id)
}
func (b SingleBackend) Runtime(input map[string]any) (map[string]any, error) {
	return b.Svc.Runtime(input)
}
func (b SingleBackend) ProjectContext(map[string]any) (map[string]any, error) {
	return b.Svc.ProjectContext()
}
func (b SingleBackend) Worktrees(input map[string]any) (any, error) { return b.Svc.Worktrees(input) }
func (b SingleBackend) Repositories() ([]map[string]any, error) {
	info, err := b.Svc.Repository()
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(info)
	m := map[string]any{}
	_ = json.Unmarshal(raw, &m)
	return []map[string]any{m}, nil
}
func (b SingleBackend) StartRuntime()      { b.Svc.StartRuntime() }
func (b SingleBackend) StopRuntime()       { b.Svc.StopRuntime() }
func (b SingleBackend) RunDue(nowMs int64) { _ = b.Svc.RunDue(nowMs) }
func (b SingleBackend) Close()             { b.Svc.Close() }

// Options configures StartServer.
type Options struct {
	Port     int
	StaticFS fs.FS
}

// RunningServer represents a running loopback HTTP server instance.
type RunningServer struct {
	HTTPServer *http.Server
	Token      string
	Port       int
	URL        string
	closeFn    func(graceMs int) error
}

// Close gracefully stops background tasks, runtime watchers, and the HTTP server.
func (rs *RunningServer) Close(graceMs ...int) error {
	ms := 5000
	if len(graceMs) > 0 && graceMs[0] > 0 {
		ms = graceMs[0]
	}
	return rs.closeFn(ms)
}

type obsAdapter struct {
	b Backend
}

func (a obsAdapter) RootPath() string                     { return a.b.RootPath() }
func (a obsAdapter) AccessController() *access.Controller { return a.b.AccessController() }
func (a obsAdapter) RegisteredProjectPaths() ([]string, error) {
	if !a.b.IsWorkspace() {
		return []string{a.b.RootPath()}, nil
	}
	projs, err := a.b.Projects()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(projs))
	for _, p := range projs {
		out = append(out, p.Project)
	}
	return out, nil
}

// StartServer starts the loopback-only HTTP server with Bearer auth, CSP, API routes, observability, and embedded UI.
func StartServer(backend Backend, opts Options) (*RunningServer, error) {
	port := opts.Port
	if port == 0 {
		port = 1435
	}
	staticFS := opts.StaticFS
	if staticFS == nil {
		return nil, errors.New("Build the RDT UI first: npm run build:ui --prefix rdt")
	}
	if _, err := fs.Stat(staticFS, "index.html"); err != nil {
		return nil, errors.New("Build the RDT UI first: npm run build:ui --prefix rdt")
	}

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)

	obsHandler := observability.NewHandler(obsAdapter{b: backend})
	fileServer := http.FileServer(http.FS(staticFS))

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHostRe.MatchString(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Loopback host required."})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")

		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
			authHeader := r.Header.Get("Authorization")
			received := strings.TrimPrefix(authHeader, "Bearer ")
			if authHeader == received {
				received = ""
			}
			if len(received) != len(token) || subtle.ConstantTimeCompare([]byte(received), []byte(token)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Open the private URL printed by the CLI."})
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin request denied."})
				return
			}

			if strings.HasPrefix(r.URL.Path, "/api/observability/") || r.URL.Path == "/api/observability" {
				obsHandler.ServeHTTP(w, r)
				return
			}

			var body map[string]any
			if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
				var err error
				body, err = readJSONBody(w, r)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				if !backend.IsWorkspace() {
					if pp, ok := body["project_path"].(string); ok && pp != "" {
						if pp != backend.RootPath() {
							writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Project is not registered."})
							return
						}
						delete(body, "project_path")
					}
				}
			}

			routeAPI(w, r, backend, body)
			return
		}

		// Static UI files
		cleanPath := strings.TrimPrefix(filepath.Clean(r.URL.Path), "/")
		if cleanPath == "" || cleanPath == "." {
			cleanPath = "index.html"
		}
		if _, err := fs.Stat(staticFS, cleanPath); err != nil {
			http.NotFound(w, r)
			return
		}
		fileServer.ServeHTTP(w, r)
	})

	maxPort := port + 30
	if maxPort > 65535 {
		maxPort = 65535
	}
	var ln net.Listener
	var actualPort int
	var lastErr error
	for candidate := port; candidate <= maxPort; candidate++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", candidate))
		if err != nil {
			lastErr = err
			if isAddrInUse(err) {
				continue
			}
			return nil, err
		}
		ln = l
		if tcpAddr, ok := l.Addr().(*net.TCPAddr); ok {
			actualPort = tcpAddr.Port
		} else {
			_ = l.Close()
			return nil, errors.New("Premium server started without a TCP address.")
		}
		break
	}
	if ln == nil {
		if lastErr != nil {
			return nil, errors.New("No available local port.")
		}
		return nil, errors.New("No available local port.")
	}

	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	backend.StartRuntime()
	stopTicker := make(chan struct{})
	go func() {
		runDueSafe(backend)
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				runDueSafe(backend)
			case <-stopTicker:
				return
			}
		}
	}()

	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "HTTP server error: %v\n", err)
		}
	}()

	var closeOnce sync.Once
	var closeErr error
	closeFn := func(graceMs int) error {
		closeOnce.Do(func() {
			close(stopTicker)
			backend.StopRuntime()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(graceMs)*time.Millisecond)
			defer cancel()
			if err := httpSrv.Shutdown(ctx); err != nil {
				closeErr = httpSrv.Close()
			}
		})
		return closeErr
	}

	return &RunningServer{
		HTTPServer: httpSrv,
		Token:      token,
		Port:       actualPort,
		URL:        fmt.Sprintf("http://127.0.0.1:%d/#%s", actualPort, token),
		closeFn:    closeFn,
	}, nil
}

func runDueSafe(backend Backend) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "Scheduled generation check failed: %v\n", r)
		}
	}()
	backend.RunDue(time.Now().UnixMilli())
}

func routeAPI(w http.ResponseWriter, r *http.Request, backend Backend, body map[string]any) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/workspace":
		projs, err := backend.Projects()
		respondResult(w, projs, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/workspace":
		p, _ := body["path"].(string)
		projs, err := backend.RegisterWorkspace(p)
		respondResult(w, projs, err)

	case r.Method == http.MethodGet && r.URL.Path == "/api/status":
		var modelVal any
		if m := backend.ModelName(); m != "" {
			modelVal = m
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"project": backend.RootPath(),
			"mode":    backend.AccessController().Mode,
			"model":   modelVal,
			"billing": "Not connected. Local testing only.",
		})

	case r.Method == http.MethodPost && r.URL.Path == "/api/graph":
		g, err := backend.Graph(body)
		respondResult(w, g, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/map":
		res, err := backend.Dispatch(r.Context(), body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/getmap":
		res, err := backend.GetMap(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/schedule":
		res, err := backend.Schedule(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/access-request":
		res, err := backend.AccessRequest(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/traces":
		res, err := backend.Traces(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/runtime":
		res, err := backend.Runtime(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/context":
		res, err := backend.ProjectContext(body)
		respondResult(w, res, err)

	case r.Method == http.MethodPost && r.URL.Path == "/api/premium/worktrees":
		res, err := backend.Worktrees(body)
		respondResult(w, res, err)

	case r.Method == http.MethodGet && r.URL.Path == "/api/premium/repositories":
		res, err := backend.Repositories()
		respondResult(w, res, err)

	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown API route."})
	}
}

func readJSONBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	limited := http.MaxBytesReader(w, r.Body, 64*1024)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, errors.New("Request body exceeds 64kb limit or could not be read.")
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, errors.New("Invalid JSON request body.")
	}
	if out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}

func respondResult(w http.ResponseWriter, res any, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func isAddrInUse(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		var sysErr *os.SyscallError
		if errors.As(opErr.Err, &sysErr) {
			return errors.Is(sysErr.Err, syscall.EADDRINUSE)
		}
		return errors.Is(opErr.Err, syscall.EADDRINUSE)
	}
	return strings.Contains(strings.ToLower(err.Error()), "address already in use")
}
