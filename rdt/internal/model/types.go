package model

// Core JSON domain structures shared across flagship packages.
// JSON tags preserve exact wire compatibility with flagship/ui, MCP clients,
// and existing SQLite rows in flagship/data/maps.db.

type Requirement struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Acceptance string `json:"acceptance,omitempty"`
	Behavior   string `json:"behavior,omitempty"`
}

type Design struct {
	Summary    string   `json:"summary"`
	Decisions  []string `json:"decisions"`
	Risks      []string `json:"risks"`
	References []string `json:"references"`
}

type Task struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	State        string   `json:"state,omitempty"`
	DependsOn    []string `json:"dependsOn"`
	Requirements []string `json:"requirements"`
	Details      []string `json:"details"`
	Evidence     string   `json:"evidence,omitempty"`
	Verification string   `json:"verification,omitempty"`
}

type Plan struct {
	Requirements      []Requirement `json:"requirements"`
	Design            *Design       `json:"design,omitempty"`
	Tasks             []Task        `json:"tasks"`
	QualityAssessment any           `json:"-"`
}

type SymbolRef struct {
	Name      string `json:"name"`
	Line      int    `json:"line,omitempty"`
	LineStart int    `json:"lineStart,omitempty"`
	LineEnd   int    `json:"lineEnd,omitempty"`
	Signature string `json:"signature"`
}

type SourceFact struct {
	Fact   string `json:"fact"`
	Line   int    `json:"line"`
	Source string `json:"source"`
}

type GraphNode struct {
	File         string       `json:"file"`
	Path         string       `json:"path"`
	Language     string       `json:"language,omitempty"`
	Exists       bool         `json:"exists"`
	Role         string       `json:"role,omitempty"`
	Symbols      []SymbolRef  `json:"symbols"`
	Matched      bool         `json:"matched"`
	EvidenceKind string       `json:"evidenceKind,omitempty"`
	Facts        []SourceFact `json:"facts"`
	MatchedTerms []string     `json:"matchedTerms"`
}

type GraphEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"`
	Evidence string `json:"evidence,omitempty"`
}

type FeedbackFact struct {
	Table     string   `json:"table"`
	Operation string   `json:"operation"`
	Columns   []string `json:"columns"`
	Line      int      `json:"line"`
}

type ReferenceEvidence struct {
	Project     string         `json:"project"`
	ProjectName string         `json:"projectName"`
	File        string         `json:"file"`
	Path        string         `json:"path"`
	ReadOnly    bool           `json:"readOnly"`
	Hash        string         `json:"hash"`
	Symbols     []SymbolRef    `json:"symbols"`
	Facts       []FeedbackFact `json:"facts"`
	Evidence    string         `json:"evidence"`
}

type FeedbackBrief struct {
	Kind        string   `json:"kind"`
	Summary     string   `json:"summary"`
	Target      string   `json:"target"`
	Tables      []string `json:"tables"`
	NonGoals    []string `json:"nonGoals"`
	Assumptions []string `json:"assumptions"`
}

type PromptRefinement struct {
	Version     int    `json:"version"`
	Original    string `json:"original"`
	Refined     string `json:"refined"`
	Changed     bool   `json:"changed"`
	Policy      string `json:"policy"`
	RequestHash string `json:"requestHash"`
	Model       string `json:"model,omitempty"`
}

type IntentSource struct {
	ID     string `json:"id"`
	Source string `json:"source"`
}

type RequestIntent struct {
	Version      int               `json:"version,omitempty"`
	Original     string            `json:"original,omitempty"`
	Outcome      string            `json:"outcome"`
	Requirements []Requirement     `json:"requirements"`
	Sources      []IntentSource    `json:"sources,omitempty"`
	Prompt       *PromptRefinement `json:"prompt,omitempty"`
}

type PlanningSnapshotRef struct {
	ID           string            `json:"id"`
	ManifestHash string            `json:"manifestHash"`
	Version      string            `json:"version,omitempty"`
	CreatedAt    int64             `json:"createdAt"`
	Coverage     *SnapshotCoverage `json:"coverage,omitempty"`
	Refresh      *SnapshotRefresh  `json:"refresh,omitempty"`
}

type SnapshotLimitation struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type SnapshotExclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type SnapshotCoverage struct {
	Files           int                  `json:"files"`
	CodeFiles       int                  `json:"codeFiles"`
	SourceOnlyFiles int                  `json:"sourceOnlyFiles"`
	ContractFiles   int                  `json:"contractFiles"`
	Symbols         int                  `json:"symbols"`
	Limitations     []SnapshotLimitation `json:"limitations"`
	Exclusions      []SnapshotExclusion  `json:"exclusions"`
}

type SnapshotRefresh struct {
	ParsedFiles int `json:"parsedFiles"`
	ReusedFiles int `json:"reusedFiles"`
}

type DiscoveryInfo struct {
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
	Scope  string `json:"scope"`
}

type Graph struct {
	RetrievalVersion       int                  `json:"retrievalVersion"`
	Project                string               `json:"project"`
	Task                   string               `json:"task"`
	Intent                 string               `json:"intent"`
	Relevance              string               `json:"relevance"`
	PlanningMode           string               `json:"planningMode,omitempty"`
	Assumptions            []string             `json:"assumptions,omitempty"`
	ReferenceEvidence      []ReferenceEvidence  `json:"referenceEvidence,omitempty"`
	Brief                  *FeedbackBrief       `json:"brief,omitempty"`
	RequestScope           []Requirement        `json:"requestScope,omitempty"`
	RequestIntent          *RequestIntent       `json:"requestIntent,omitempty"`
	PlanningSnapshot       *PlanningSnapshotRef `json:"planningSnapshot,omitempty"`
	Discovery              *DiscoveryInfo       `json:"discovery,omitempty"`
	Nodes                  []GraphNode          `json:"nodes"`
	ImplementationEvidence any                  `json:"implementationEvidence,omitempty"`
	Edges                  []GraphEdge          `json:"edges"`
	Questions              []string             `json:"questions"`
	Warnings               []string             `json:"warnings"`
	Handoff                string               `json:"handoff"`
	GenerationRequired     bool                 `json:"generationRequired,omitempty"`
	PlanningOwnerPaths     []string             `json:"planningOwnerPaths,omitempty"`
	DesignBrief            string               `json:"designBrief,omitempty"`
	PlanningEngine         string               `json:"planningEngine,omitempty"`
	ProjectMemory          any                  `json:"projectMemory,omitempty"`
	CurrentBehavior        any                  `json:"currentBehavior,omitempty"`
	SourceRetrieval        any                  `json:"sourceRetrieval,omitempty"`
	PlanningWorkflow       any                  `json:"planningWorkflow,omitempty"`
}

type RequestHistoryEntry struct {
	Title         string `json:"title"`
	Clarification string `json:"clarification"`
	Revision      int    `json:"revision"`
	SavedAt       int64  `json:"savedAt"`
}

type GenerationInfo struct {
	Mode              string `json:"mode"`
	State             string `json:"state"`
	Model             string `json:"model,omitempty"`
	Pipeline          string `json:"pipeline,omitempty"`
	PlanningRule      string `json:"planningRule,omitempty"`
	Error             string `json:"error,omitempty"`
	Category          string `json:"category,omitempty"`
	QualityAssessment any    `json:"qualityAssessment,omitempty"`
}

type GenerationAttempt struct {
	State            string               `json:"state"`
	BaseRevision     int                  `json:"baseRevision"`
	RecordedAt       int64                `json:"recordedAt"`
	Request          string               `json:"request"`
	PlanningSnapshot *PlanningSnapshotRef `json:"planningSnapshot"`
	RequestIntent    *RequestIntent       `json:"requestIntent"`
}

type ContractConsumer struct {
	Project string `json:"project"`
	Path    string `json:"path"`
}

type ContractAPI struct {
	Path      string             `json:"path"`
	Kind      string             `json:"kind"`
	Consumers []ContractConsumer `json:"consumers,omitempty"`
}

type ContractSymbol struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type VerificationContract struct {
	Files   []string         `json:"files"`
	APIs    []ContractAPI    `json:"apis,omitempty"`
	Symbols []ContractSymbol `json:"symbols"`
}

type Guardrails struct {
	MaxFiles       int      `json:"maxFiles"`
	ForbiddenPaths []string `json:"forbiddenPaths"`
}

type ContractArtifact struct {
	Path      string             `json:"path"`
	Kind      string             `json:"kind"`
	Consumers []ContractConsumer `json:"consumers,omitempty"`
	Document  map[string]any     `json:"document,omitempty"`
}

type ContractBaseline struct {
	CapturedAt int64              `json:"capturedAt"`
	Artifacts  []ContractArtifact `json:"artifacts"`
}

type Capabilities struct {
	Security            bool `json:"security"`
	CodeReview          bool `json:"codeReview"`
	TestSuite           bool `json:"testSuite"`
	AutonomousExecution bool `json:"autonomousExecution"`
}

type Map struct {
	ID                   string                `json:"id"`
	Project              string                `json:"project"`
	Title                string                `json:"title"`
	Clarification        string                `json:"clarification,omitempty"`
	Prompt               *PromptRefinement     `json:"prompt,omitempty"`
	SchemaVersion        int                   `json:"schemaVersion"`
	ReviewEpoch          int                   `json:"reviewEpoch"`
	Revision             int                   `json:"revision"`
	Approved             bool                  `json:"approved"`
	Refined              bool                  `json:"refined,omitempty"`
	CreatedAt            int64                 `json:"createdAt"`
	Graph                Graph                 `json:"graph"`
	Requirements         []Requirement         `json:"requirements"`
	Design               *Design               `json:"design,omitempty"`
	Tasks                []Task                `json:"tasks"`
	Security             []any                 `json:"security"`
	CodeReview           []any                 `json:"codeReview"`
	TestSuite            []any                 `json:"testSuite"`
	Generation           *GenerationInfo       `json:"generation,omitempty"`
	GenerationAttempt    *GenerationAttempt    `json:"generationAttempt,omitempty"`
	RequestHistory       []RequestHistoryEntry `json:"requestHistory,omitempty"`
	PlanningSnapshot     *PlanningSnapshotRef  `json:"planningSnapshot,omitempty"`
	RequestIntent        *RequestIntent        `json:"requestIntent,omitempty"`
	VerificationContract *VerificationContract `json:"verificationContract,omitempty"`
	Guardrails           *Guardrails           `json:"guardrails,omitempty"`
	ApprovalBase         *string               `json:"approvalBase,omitempty"`
	ContractBaseline     *ContractBaseline     `json:"contractBaseline,omitempty"`
	// Presentation-time fields:
	ContractAnalysis    any           `json:"contractAnalysis,omitempty"`
	PlanningIssues      []string      `json:"planningIssues,omitempty"`
	Capabilities        *Capabilities `json:"capabilities,omitempty"`
	GenerationJob       any           `json:"generationJob,omitempty"`
	Analysis            any           `json:"analysis,omitempty"`
	ProjectContext      any           `json:"projectContext,omitempty"`
	PlanningHandoff     any           `json:"planningHandoff,omitempty"`
	Execution           any           `json:"execution"`
	MemoryPublication   any           `json:"memoryPublication,omitempty"`
	ExecutionEnabled    *bool         `json:"executionEnabled,omitempty"`
	GoalStatus          string        `json:"goalStatus,omitempty"`
	Traces              any           `json:"traces,omitempty"`
	HandoffInstructions []string      `json:"handoffInstructions,omitempty"`
	Handoff             any           `json:"handoff,omitempty"`
}

// CatalogFile represents an indexed file in evidenceCatalog / planningCatalog.
type CatalogFile struct {
	ID                 string       `json:"id"`
	Path               string       `json:"path"`
	Kind               string       `json:"kind,omitempty"`
	Facts              []SourceFact `json:"facts,omitempty"`
	Symbols            []SymbolRef  `json:"symbols,omitempty"`
	OmittedSymbolCount int          `json:"omittedSymbolCount,omitempty"`
}

// CodeSymbol is the parsed declaration representation from CodeParser.
type CodeSymbol struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	FilePath      string `json:"filePath"`
	LineStart     int    `json:"lineStart"`
	LineEnd       int    `json:"lineEnd"`
	Language      string `json:"language"`
	BodyText      string `json:"bodyText"`
	SignatureText string `json:"signatureText"`
}

type SymbolCall struct {
	Caller    string `json:"caller"`
	Callee    string `json:"callee"`
	LineStart int    `json:"lineStart"`
}

type HTTPRoute struct {
	Method        string `json:"method"`
	Path          string `json:"path"`
	HandlerSymbol string `json:"handlerSymbol"`
	FilePath      string `json:"filePath"`
	LineStart     int    `json:"lineStart"`
	Framework     string `json:"framework"`
}
