package store

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"

	"github.com/infimium-ai/infimium-agent/rdt/internal/contracts"
	"github.com/infimium-ai/infimium-agent/rdt/internal/graph"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/planning"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

func ApplyDefaultChecks(m *model.Map) {
	m.Security = []any{}
	m.CodeReview = []any{}
	m.TestSuite = []any{}
}

func Fingerprint(m *model.Map) *string {
	if m.VerificationContract != nil {
		return contracts.SourceSnapshot(m)
	}
	if len(m.Graph.Nodes) == 0 {
		return nil
	}
	nodes := append([]model.GraphNode{}, m.Graph.Nodes...)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].File < nodes[j].File })
	h := sha256.New()
	for _, node := range nodes {
		h.Write([]byte(node.File))
		real, err := filepath.EvalSymlinks(node.File)
		if err != nil || !util.Within(m.Project, real) {
			return nil
		}
		st, err := os.Stat(real)
		if err != nil || st.Size() > 2_000_000 {
			return nil
		}
		raw, err := os.ReadFile(real)
		if err != nil {
			return nil
		}
		h.Write(raw)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return &sum
}

func PresentMap(m *model.Map) *model.Map {
	m.ContractAnalysis = contracts.InspectContracts(m)
	if m.ContractBaseline != nil {
		stripped := make([]model.ContractArtifact, len(m.ContractBaseline.Artifacts))
		for i, a := range m.ContractBaseline.Artifacts {
			a.Document = nil
			stripped[i] = a
		}
		m.ContractBaseline = &model.ContractBaseline{
			CapturedAt: m.ContractBaseline.CapturedAt,
			Artifacts:  stripped,
		}
	}
	issues := []string{}
	for _, ref := range m.Graph.ReferenceEvidence {
		if !graph.FeedbackReferenceFresh(ref) {
			issues = append(issues, "Reference source changed; refresh the draft before approval.")
			break
		}
	}
	planView := &model.Plan{Requirements: m.Requirements, Design: m.Design, Tasks: m.Tasks}
	if err := planning.ValidateArchitecture(planView, m.Graph); err != nil {
		issues = append(issues, err.Error())
	}
	if err := planning.ValidatePlanContent(planView); err != nil {
		issues = append(issues, err.Error())
	}
	if m.Generation == nil || m.Generation.State != "awaiting-generation" {
		if err := planning.ValidateScope(planView, m.Graph.Task, nil); err != nil {
			issues = append(issues, err.Error())
		}
	}
	m.PlanningIssues = issues
	ApplyDefaultChecks(m)
	m.Capabilities = &model.Capabilities{
		Security:            false,
		CodeReview:          false,
		TestSuite:           false,
		AutonomousExecution: false,
	}
	return m
}
