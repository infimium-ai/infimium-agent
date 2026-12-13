package observability

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var digitsRe = regexp.MustCompile(`^\d+$`)

// ServiceProvider supplies authorization and registered project boundaries to the observability HTTP handler.
type ServiceProvider interface {
	RootPath() string
	AccessController() *access.Controller
	RegisteredProjectPaths() ([]string, error)
}

// NewHandler returns an http.Handler mounted at /api/observability (with prefix stripped or full path).
func NewHandler(svc ServiceProvider) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown API route."})
			return
		}
		if _, err := svc.AccessController().Require("infimium_map"); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		projects, err := svc.RegisteredProjectPaths()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		allowed := make(map[string]bool, len(projects))
		for _, p := range projects {
			allowed[p] = true
		}

		observed := svc.RootPath()
		if qProj := r.URL.Query().Get("project"); qProj != "" {
			resolved, err := util.ProjectRoot(qProj)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			observed = resolved
		}
		if !allowed[observed] {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Project is not registered."})
			return
		}

		resolveScope := func() (string, error) {
			if r.URL.Query().Get("scope") != "workspace" {
				return "project", nil
			}
			info := ReadPlaygroundScope(observed)
			for _, p := range info.Projects {
				if !allowed[p.Path] {
					return "", errors.New("Register all workspace projects before requesting workspace observability.")
				}
			}
			return "workspace", nil
		}

		subpath := strings.TrimPrefix(r.URL.Path, "/api/observability")
		if subpath == "" {
			subpath = "/"
		}

		switch subpath {
		case "/scope":
			info := ReadPlaygroundScope(observed)
			filteredProjs := []ScopeProject{}
			for _, p := range info.Projects {
				if allowed[p.Path] {
					filteredProjs = append(filteredProjs, p)
				}
			}
			filteredWS := []ScopeWorkspace{}
			for _, ws := range info.Workspaces {
				ps := []ScopeProject{}
				for _, p := range ws.Projects {
					if allowed[p.Path] {
						ps = append(ps, p)
					}
				}
				if len(ps) > 0 {
					ws.Projects = ps
					filteredWS = append(filteredWS, ws)
				}
			}
			info.Projects = filteredProjs
			info.Workspaces = filteredWS
			writeJSON(w, http.StatusOK, info)

		case "/workspace":
			info := ReadPlaygroundScope(observed)
			if info.Mode == "workspace" {
				for _, p := range info.Projects {
					if !allowed[p.Path] {
						writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Register all workspace projects before requesting the workspace graph."})
						return
					}
				}
			}
			writeJSON(w, http.StatusOK, ReadPlaygroundWorkspace(observed))

		case "/health":
			writeJSON(w, http.StatusOK, ReadPlaygroundHealth(r.Context(), observed))

		case "/pulse":
			writeJSON(w, http.StatusOK, ReadPlaygroundPulse(observed))

		case "/memory":
			writeJSON(w, http.StatusOK, ReadPlaygroundMemory(observed))

		case "/metrics":
			writeJSON(w, http.StatusOK, ReadPlaygroundMetrics(observed))

		case "/index/symbols":
			sc, err := resolveScope()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			page := queryInt(r.URL.Query().Get("page"), 1, 10000)
			limit := queryInt(r.URL.Query().Get("limit"), 20, 100)
			q := r.URL.Query().Get("query")
			if len(q) > 500 {
				q = q[:500]
			}
			writeJSON(w, http.StatusOK, ReadPlaygroundSymbols(observed, page, limit, q, sc))

		case "/index/files":
			sc, err := resolveScope()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, ReadPlaygroundIndexFiles(observed, sc))

		case "/logs":
			sc, err := resolveScope()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			limit := queryInt(r.URL.Query().Get("limit"), 80, 200)
			writeJSON(w, http.StatusOK, ReadPlaygroundLogs(observed, limit, sc))

		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown API route."})
		}
	})
}

func queryInt(raw string, fallback, maxVal int) int {
	if !digitsRe.MatchString(raw) {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if n < 1 {
		return 1
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
