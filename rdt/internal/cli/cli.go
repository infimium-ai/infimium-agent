package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/mcp"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/ollama"
	"github.com/infimium-ai/infimium-agent/rdt/internal/planning"
	"github.com/infimium-ai/infimium-agent/rdt/internal/server"
	"github.com/infimium-ai/infimium-agent/rdt/internal/service"
)

var qwenModelRe = regexp.MustCompile(`(?i)^qwen3(?:\.5)?(?::|$)`)

type parsedFlags struct {
	project        string
	workspace      string
	agent          string
	verifyTests    string
	graphDB        string
	memoryDB       string
	mapDB          string
	localDev       bool
	license        string
	publicKey      string
	port           string
	open           bool
	model          string
	hostOnly       bool
	smoke          bool
	planningEngine string
	help           bool
	positionals    []string
}

func parseCLIArgs(args []string) (parsedFlags, error) {
	f := parsedFlags{planningEngine: "legacy"}
	stringFlags := map[string]*string{
		"--project":         &f.project,
		"--workspace":       &f.workspace,
		"--agent":           &f.agent,
		"--verify-tests":    &f.verifyTests,
		"--graph-db":        &f.graphDB,
		"--memory-db":       &f.memoryDB,
		"--map-db":          &f.mapDB,
		"--license":         &f.license,
		"--public-key":      &f.publicKey,
		"--port":            &f.port,
		"--model":           &f.model,
		"--planning-engine": &f.planningEngine,
	}
	boolFlags := map[string]*bool{
		"--local-dev": &f.localDev,
		"--open":      &f.open,
		"--host-only": &f.hostOnly,
		"--smoke":     &f.smoke,
		"--help":      &f.help,
		"-h":          &f.help,
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			f.positionals = append(f.positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "--") && strings.Contains(arg, "=") {
			parts := strings.SplitN(arg, "=", 2)
			if target, ok := stringFlags[parts[0]]; ok {
				*target = parts[1]
				continue
			}
			if target, ok := boolFlags[parts[0]]; ok {
				b, err := strconv.ParseBool(parts[1])
				if err != nil {
					return f, fmt.Errorf("Invalid boolean value for %s", parts[0])
				}
				*target = b
				continue
			}
			return f, fmt.Errorf("Unknown option: %s", parts[0])
		}
		if target, ok := boolFlags[arg]; ok {
			*target = true
			continue
		}
		if target, ok := stringFlags[arg]; ok {
			if i+1 >= len(args) {
				return f, fmt.Errorf("Option %s requires a value.", arg)
			}
			i++
			*target = args[i]
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return f, fmt.Errorf("Unknown option: %s", arg)
		}
		f.positionals = append(f.positionals, arg)
	}
	return f, nil
}

const helpText = `Private Infimium flagship preview
Commands: doctor, prepare-tokenizer, graph <task>, map [task], getmap [id], infimium_getmap [id], resume <id>, serve, mcp
Required for project commands: --project /absolute/project
Local testing: --local-dev
Run doctor before serve. Select --model qwen3.5:9b explicitly, or --host-only for MCP-agent planning. No cloud generation fallback.
Experimental planner: --planning-engine evidence (default: legacy; live quality not release-approved)
Paid access: --license /path/entitlement.json --public-key /path/public.pem
Optional: --graph-db /path/infimium.db --memory-db /path/infimium.db --map-db /path/maps.db --port 1435 --open`

// Run executes the flagship CLI with the given arguments and embedded static UI filesystem.
func Run(ctx context.Context, args []string, staticFS fs.FS, stdin io.Reader, stdout, stderr io.Writer) int {
	flags, err := parseCLIArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}

	command := "help"
	var cmdArgs []string
	if len(flags.positionals) > 0 {
		command = flags.positionals[0]
		cmdArgs = flags.positionals[1:]
	}

	if command == "help" || flags.help {
		fmt.Fprintln(stdout, helpText)
		return 0
	}

	graphDB := flags.graphDB
	if graphDB == "" {
		graphDB = service.DefaultGraphDB()
	} else {
		graphDB, _ = filepath.Abs(graphDB)
	}
	mapDB := flags.mapDB
	if mapDB == "" {
		mapDB = service.DefaultMapDB()
	} else {
		mapDB, _ = filepath.Abs(mapDB)
	}
	memoryDB := flags.memoryDB
	if memoryDB == "" {
		memoryDB = graphDB
	} else {
		memoryDB, _ = filepath.Abs(memoryDB)
	}

	if command == "doctor" {
		report := service.PremiumDoctor(ctx, service.DoctorOptions{
			Project:        flags.project,
			GraphDB:        graphDB,
			MapDB:          mapDB,
			Model:          flags.model,
			HostOnly:       flags.hostOnly,
			PlanningEngine: flags.planningEngine,
			LocalDev:       flags.localDev,
			LicensePath:    flags.license,
			PublicKey:      flags.publicKey,
			Smoke:          flags.smoke,
		})
		fmt.Fprintln(stdout, service.FormatPremiumDoctor(report))
		if !report.Ready {
			return 1
		}
		return 0
	}

	if command == "prepare-tokenizer" {
		if flags.model == "" || !qwenModelRe.MatchString(flags.model) {
			fmt.Fprintln(stderr, "Choose a supported installed Qwen model with --model. No project data is uploaded.")
			return 1
		}
		if _, err := ollama.TokenCounter(flags.model); err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		fmt.Fprintf(stdout, "Pinned tokenizer verified for %s. Rerun Premium doctor.\n", flags.model)
		return 0
	}

	if flags.agent != "" || flags.verifyTests != "" {
		fmt.Fprintln(stderr, "Autonomous execution and Test Suite are unavailable in this edition. Contact team@infimium.com.")
		return 1
	}
	if flags.project == "" {
		fmt.Fprintln(stderr, "An explicit --project path is required.")
		return 1
	}
	if flags.hostOnly && flags.model != "" {
		fmt.Fprintln(stderr, "Choose --host-only or --model, not both.")
		return 1
	}
	if flags.model == "" && !flags.hostOnly && (command == "serve" || command == "map") {
		fmt.Fprintln(stderr, "Choose --model explicitly or --host-only. Run doctor for local setup steps.")
		return 1
	}

	if (flags.model != "" && (command == "serve" || command == "map" || command == "mcp")) ||
		(flags.hostOnly && (command == "serve" || command == "map")) {
		report := service.PremiumDoctor(ctx, service.DoctorOptions{
			Project:        flags.project,
			GraphDB:        graphDB,
			MapDB:          mapDB,
			Model:          flags.model,
			HostOnly:       flags.hostOnly,
			PlanningEngine: flags.planningEngine,
			LocalDev:       flags.localDev,
			LicensePath:    flags.license,
			PublicKey:      flags.publicKey,
		})
		if !report.Ready {
			fmt.Fprintln(stderr, service.FormatPremiumDoctor(report))
			return 1
		}
	}

	var pubKeyPEM string
	if flags.publicKey != "" {
		data, err := os.ReadFile(flags.publicKey)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		pubKeyPEM = string(data)
	}
	acc := access.CreateAccess(access.Options{
		LocalDev:    flags.localDev,
		LicensePath: flags.license,
		PublicKey:   pubKeyPEM,
	})
	reqFeature := "infimium_map"
	if command == "graph" {
		reqFeature = "graph_engineering"
	}
	if _, err := acc.Require(reqFeature); err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}

	var planner planning.Planner
	if flags.model != "" {
		lp, err := planning.NewLocalPlanner(flags.model, planning.LocalPlannerOptions{
			Engine: flags.planningEngine,
		})
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		planner = lp
	}

	ws, err := service.CreateWorkspaceService(service.WorkspaceOptions{
		Project:   flags.project,
		Workspace: flags.workspace,
		GraphDB:   graphDB,
		MapDB:     mapDB,
		MemoryDB:  memoryDB,
		Access:    acc,
		Planner:   planner,
		Model:     flags.model,
	})
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	backend := server.WorkspaceBackend{WS: ws}

	switch command {
	case "serve":
		port := 1435
		if flags.port != "" {
			p, err := strconv.Atoi(flags.port)
			if err != nil || p < 1024 || p > 65535 {
				ws.Close()
				fmt.Fprintln(stderr, "Port must be 1024–65535.")
				return 1
			}
			port = p
		}
		running, err := server.StartServer(backend, server.Options{
			Port:     port,
			StaticFS: staticFS,
		})
		if err != nil {
			ws.Close()
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		plannerDesc := flags.model
		if plannerDesc == "" {
			plannerDesc = "host-agent; local generation unavailable"
		}
		fmt.Fprintf(stderr, "Private Infimium Premium (%s)\nPlanner: %s\n%s\n", acc.Mode, plannerDesc, running.URL)
		if flags.open {
			_ = openBrowser(running.URL)
		}
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		select {
		case <-sigCh:
		case <-ctx.Done():
		}
		signal.Stop(sigCh)
		if err := running.Close(5000); err != nil {
			fmt.Fprintf(stderr, "Premium shutdown failed: %v\n", err)
			ws.Close()
			return 1
		}
		ws.Close()
		return 0

	case "mcp":
		if err := mcp.ServeStdio(ctx, backend, stdin, stdout); err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		return 0

	case "graph":
		defer ws.Close()
		res, err := ws.Graph(map[string]any{"task": strings.Join(cmdArgs, " ")})
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		printIndentedJSON(stdout, res)
		return 0

	case "resume", "getmap", "infimium_getmap":
		defer ws.Close()
		in := map[string]any{}
		if len(cmdArgs) > 0 && cmdArgs[0] != "" {
			in["id"] = cmdArgs[0]
		}
		res, err := ws.GetMap(in)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		printIndentedJSON(stdout, res)
		return 0

	case "map":
		defer ws.Close()
		task := strings.Join(cmdArgs, " ")
		if task == "" && isTerminal(stdin) {
			fmt.Fprint(stdout, "What would you like to build? ")
			sc := bufio.NewScanner(stdin)
			if sc.Scan() {
				task = sc.Text()
			}
		}
		res, err := ws.Dispatch(ctx, map[string]any{"action": "create", "task": task})
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1
		}
		m, ok := res.(*model.Map)
		if !ok {
			printIndentedJSON(stdout, res)
			return 0
		}
		genMode, genState := "", ""
		if m.Generation != nil {
			genMode = m.Generation.Mode
			genState = m.Generation.State
		}
		fmt.Fprintf(stdout, "\n%s\nMap %s\nGeneration: %s / %s\n\n", m.Title, m.ID, genMode, genState)
		for idx, t := range m.Tasks {
			fmt.Fprintf(stdout, "%d. [ ] %s\n", idx+1, t.Title)
			for _, d := range t.Details {
				fmt.Fprintf(stdout, "   - %s\n", d)
			}
		}
		fmt.Fprintf(stdout, "\nSecurity, Code Review and Test Suite are unavailable in this edition.\nUse getmap %s for the full agent context.\n", m.ID)
		return 0

	default:
		ws.Close()
		fmt.Fprintln(stderr, "Unknown private command. Run help.")
		return 1
	}
}

func printIndentedJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintln(w, string(b))
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return errors.New("unsupported platform")
	}
	return cmd.Start()
}
