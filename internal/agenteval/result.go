package agenteval

import "time"

// Results is everything one `exhibit-eval run` produced. It is written to
// results.json and is the only input the report needs, so a report can be
// regenerated, or several runs merged, without re-running anything.
type Results struct {
	Suite     string    `json:"suite"`
	StartedAt time.Time `json:"started_at"`
	Duration  float64   `json:"duration_seconds"`
	GitCommit string    `json:"git_commit,omitempty"`
	// Variants records each variant as run, with the exact system prompt.
	Variants []VariantRecord `json:"variants"`
	Cases    []Case          `json:"cases"`
	Runs     []*Run          `json:"runs"`
	Judge    *Judging        `json:"judge,omitempty"`
}

// VariantRecord is a variant plus what it resolved to at run time.
type VariantRecord struct {
	Variant
	SystemPrompt string `json:"system_prompt"`
}

// Run is one (variant, case, repetition) conversation and its scores.
type Run struct {
	Variant    string `json:"variant"`
	Case       string `json:"case"`
	Repetition int    `json:"repetition"`
	// Dir is the run's folder, relative to the results directory.
	Dir string `json:"dir"`

	StartedAt time.Time `json:"started_at"`
	Duration  float64   `json:"duration_seconds"`
	// Error is set when the conversation could not complete: the agent never
	// settled, a provider refused, or nothing was saved.
	Error string `json:"error,omitempty"`

	ArtifactID string `json:"artifact_id,omitempty"`
	Title      string `json:"title,omitempty"`
	SourceSize int    `json:"source_bytes"`
	HasWidget  bool   `json:"has_widget"`
	// Reply is the agent's last message to the user.
	Reply string `json:"reply,omitempty"`

	Process     Process      `json:"process"`
	Checks      []Check      `json:"checks"`
	Consistency *Consistency `json:"consistency,omitempty"`
	Browser     *BrowserPass `json:"browser,omitempty"`
	Judgement   *Judgement   `json:"judgement,omitempty"`
}

// Process describes how the agent worked, independent of what it made.
type Process struct {
	Turns        int            `json:"turns"`
	ToolCalls    map[string]int `json:"tool_calls"`
	ToolErrors   int            `json:"tool_errors"`
	Questions    int            `json:"questions"`
	InputTokens  int64          `json:"input_tokens"`
	OutputTokens int64          `json:"output_tokens"`
	CacheRead    int64          `json:"cache_read_tokens"`
	CostUSD      float64        `json:"cost_usd"`
	// RereadsAfterSave counts get_artifact/get_widget calls that came straight
	// after a successful save of the same thing, which the role prompt asks
	// the agent not to do.
	RereadsAfterSave int `json:"rereads_after_save"`
}

// Check is one deterministic pass/fail judgement about an artifact.
type Check struct {
	Name string `json:"name"`
	// Status is pass, fail or skip. A skipped check does not apply to this
	// artifact (no localStorage, so no storage contract) and counts neither way.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

const (
	statusPass = "pass"
	statusFail = "fail"
	statusSkip = "skip"
)

// TotalToolCalls sums the per-tool counts.
func (p Process) TotalToolCalls() int {
	n := 0
	for _, c := range p.ToolCalls {
		n += c
	}
	return n
}

// CheckRate is the share of applicable checks that passed, or -1 when none
// applied.
func (r *Run) CheckRate() float64 {
	pass, total := 0, 0
	for _, c := range r.Checks {
		switch c.Status {
		case statusPass:
			pass++
			total++
		case statusFail:
			total++
		}
	}
	if total == 0 {
		return -1
	}
	return float64(pass) / float64(total)
}
