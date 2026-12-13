package agenteval

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// WriteResults writes results.json, summary.md and report.html into dir.
func WriteResults(dir string, res *Results) error {
	if err := writeJSON(filepath.Join(dir, "results.json"), res); err != nil {
		return err
	}
	sum := Summarize(res)
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(sum.Markdown()), 0o644); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "report.html"))
	if err != nil {
		return err
	}
	defer f.Close()
	return reportTemplate.ExecuteTemplate(f, "report.html.tmpl", sum)
}

// LoadResults reads results.json from each directory and merges them into one
// set whose run and screenshot paths are relative to outDir, so a report can
// compare runs made at different times. A variant name that appears in more
// than one directory is suffixed with "@<directory name>".
func LoadResults(outDir string, dirs ...string) (*Results, error) {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return nil, err
	}
	merged := &Results{}
	counts := map[string]int{}
	var loaded []*Results
	for _, d := range dirs {
		raw, err := os.ReadFile(filepath.Join(d, "results.json"))
		if err != nil {
			return nil, err
		}
		var r Results
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", d, err)
		}
		for _, v := range r.Variants {
			counts[v.Name]++
		}
		loaded = append(loaded, &r)
	}
	seenCase := map[string]bool{}
	for i, r := range loaded {
		absDir, err := filepath.Abs(dirs[i])
		if err != nil {
			return nil, err
		}
		rebase := func(p string) string {
			rel, err := filepath.Rel(absOut, filepath.Join(absDir, p))
			if err != nil {
				return p
			}
			return filepath.ToSlash(rel)
		}
		rename := func(name string) string {
			if counts[name] > 1 {
				return name + "@" + filepath.Base(absDir)
			}
			return name
		}
		if i == 0 {
			merged.Suite, merged.StartedAt, merged.GitCommit, merged.Judge = r.Suite, r.StartedAt, r.GitCommit, r.Judge
		} else if r.Suite != merged.Suite {
			merged.Suite += " + " + r.Suite
		}
		merged.Duration += r.Duration
		for _, v := range r.Variants {
			v.Name = rename(v.Name)
			merged.Variants = append(merged.Variants, v)
		}
		for _, c := range r.Cases {
			if !seenCase[c.ID] {
				seenCase[c.ID] = true
				merged.Cases = append(merged.Cases, c)
			}
		}
		for _, run := range r.Runs {
			run.Variant = rename(run.Variant)
			run.Dir = rebase(run.Dir)
			if run.Browser != nil {
				for j := range run.Browser.Shots {
					run.Browser.Shots[j].File = rebase(run.Browser.Shots[j].File)
				}
			}
			merged.Runs = append(merged.Runs, run)
		}
	}
	return merged, nil
}

// Summary is the aggregated view of a Results, shared by both reports.
type Summary struct {
	*Results
	Rows       []VariantRow
	CheckNames []string
	CaseRows   []CaseRow
	Dimensions []string
	HasJudge   bool
	HasBrowser bool
}

// VariantRow aggregates every run of one variant.
type VariantRow struct {
	VariantRecord
	Runs          int
	Completed     int
	CheckRate     float64
	Consistency   float64
	JudgeOverall  float64
	JudgeDims     map[string]float64
	Requirements  float64
	CostUSD       float64 // mean per run
	JudgeCostUSD  float64 // total
	Tokens        float64 // mean input+output per run
	Seconds       float64
	ToolCalls     float64
	ToolErrors    float64
	Questions     int
	Rereads       float64
	CheckPassRate map[string]float64 // check name → pass share; absent when it never applied
}

// CaseRow is one case across every variant.
type CaseRow struct {
	Case  Case
	Cells []CaseCell // in Rows order
}

// CaseCell is one variant's runs of one case.
type CaseCell struct {
	Variant   string
	Runs      []*Run
	CheckRate float64
	Judge     float64
}

func Summarize(res *Results) *Summary {
	s := &Summary{Results: res, Dimensions: judgeDimensions}
	byVariant := map[string][]*Run{}
	for _, r := range res.Runs {
		byVariant[r.Variant] = append(byVariant[r.Variant], r)
		if r.Judgement != nil && r.Judgement.Error == "" {
			s.HasJudge = true
		}
		if r.Browser != nil {
			s.HasBrowser = true
		}
	}
	checkSet := map[string]bool{}
	for _, v := range res.Variants {
		row := aggregate(v, byVariant[v.Name])
		for name := range row.CheckPassRate {
			checkSet[name] = true
		}
		s.Rows = append(s.Rows, row)
	}
	s.CheckNames = orderedChecks(checkSet)
	for _, c := range res.Cases {
		cr := CaseRow{Case: c}
		for _, v := range res.Variants {
			var runs []*Run
			for _, r := range byVariant[v.Name] {
				if r.Case == c.ID {
					runs = append(runs, r)
				}
			}
			sort.Slice(runs, func(i, j int) bool { return runs[i].Repetition < runs[j].Repetition })
			cell := CaseCell{Variant: v.Name, Runs: runs, CheckRate: meanOf(runs, func(r *Run) float64 { return r.CheckRate() })}
			cell.Judge = meanOf(runs, func(r *Run) float64 {
				if r.Judgement == nil || r.Judgement.Error != "" {
					return -1
				}
				return r.Judgement.Overall
			})
			cr.Cells = append(cr.Cells, cell)
		}
		s.CaseRows = append(s.CaseRows, cr)
	}
	return s
}

func aggregate(v VariantRecord, runs []*Run) VariantRow {
	row := VariantRow{VariantRecord: v, Runs: len(runs), JudgeDims: map[string]float64{}, CheckPassRate: map[string]float64{}}
	passes, totals := map[string]int{}, map[string]int{}
	for _, r := range runs {
		if r.SourceSize > 0 {
			row.Completed++
		}
		row.Questions += r.Process.Questions
		if r.Judgement != nil {
			row.JudgeCostUSD += r.Judgement.CostUSD
		}
		for _, c := range r.Checks {
			if c.Status == statusSkip {
				continue
			}
			totals[c.Name]++
			if c.Status == statusPass {
				passes[c.Name]++
			}
		}
	}
	for name, n := range totals {
		row.CheckPassRate[name] = float64(passes[name]) / float64(n)
	}
	row.CheckRate = meanOf(runs, func(r *Run) float64 { return r.CheckRate() })
	row.Consistency = meanOf(runs, func(r *Run) float64 {
		if r.Consistency == nil {
			return -1
		}
		return r.Consistency.Score
	})
	judged := func(f func(*Judgement) float64) float64 {
		return meanOf(runs, func(r *Run) float64 {
			if r.Judgement == nil || r.Judgement.Error != "" {
				return -1
			}
			return f(r.Judgement)
		})
	}
	row.JudgeOverall = judged(func(j *Judgement) float64 { return j.Overall })
	row.Requirements = judged(func(j *Judgement) float64 { return j.RequirementsMet })
	for _, d := range judgeDimensions {
		row.JudgeDims[d] = judged(func(j *Judgement) float64 {
			if s, ok := j.score(d); ok {
				return float64(s)
			}
			return -1
		})
	}
	all := func(f func(*Run) float64) float64 { return meanOf(runs, f) }
	row.CostUSD = all(func(r *Run) float64 { return r.Process.CostUSD })
	row.Tokens = all(func(r *Run) float64 { return float64(r.Process.InputTokens + r.Process.OutputTokens) })
	row.Seconds = all(func(r *Run) float64 { return r.Duration })
	row.ToolCalls = all(func(r *Run) float64 { return float64(r.Process.TotalToolCalls()) })
	row.ToolErrors = all(func(r *Run) float64 { return float64(r.Process.ToolErrors) })
	row.Rereads = all(func(r *Run) float64 { return float64(r.Process.RereadsAfterSave) })
	return row
}

// meanOf averages f over runs, ignoring negative values (not applicable).
// It returns -1 when nothing applied.
func meanOf(runs []*Run, f func(*Run) float64) float64 {
	total, n := 0.0, 0
	for _, r := range runs {
		if v := f(r); v >= 0 {
			total += v
			n++
		}
	}
	if n == 0 {
		return -1
	}
	return total / float64(n)
}

// The standard checks come first, in a fixed order; case-specific ones
// (matches:, uses:, …) follow alphabetically.
var standardChecks = []string{
	"document_basics", "dark_mode", "colors_in_custom_properties", "artifact_bar", "storage_contract",
	"pinned_dependencies", "widget", "persistence", "seed_changed", "keeps_saved_data", "no_new_origins", "runtime_errors", "renders_content", "phone_layout", "dark_mode_renders",
}

func orderedChecks(present map[string]bool) []string {
	var out []string
	for _, n := range standardChecks {
		if present[n] {
			out = append(out, n)
			delete(present, n)
		}
	}
	var rest []string
	for n := range present {
		rest = append(rest, n)
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// Markdown renders the summary as a markdown document.
func (s *Summary) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", s.Suite)
	fmt.Fprintf(&b, "%s · %d run(s) · %.0fs", s.StartedAt.Format("2006-01-02 15:04 MST"), len(s.Runs), s.Duration)
	if s.GitCommit != "" {
		fmt.Fprintf(&b, " · commit %s", s.GitCommit)
	}
	if s.Judge != nil {
		fmt.Fprintf(&b, " · judge %s/%s", s.Judge.Provider, s.Judge.Model)
	}
	b.WriteString("\n\n## Variants\n\n")
	b.WriteString("| variant | model | completed | checks | consistency | judge | requirements | cost/run | tokens/run | time/run | tool calls | tool errors | questions | rereads |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range s.Rows {
		fmt.Fprintf(&b, "| %s | %s | %d/%d | %s | %s | %s | %s | $%.4f | %.0f | %.0fs | %.1f | %.1f | %d | %.1f |\n",
			r.Name, r.Provider+"/"+r.Model, r.Completed, r.Runs, Pct(r.CheckRate), Num(r.Consistency), Num(r.JudgeOverall), Pct(r.Requirements),
			r.CostUSD, r.Tokens, r.Seconds, r.ToolCalls, r.ToolErrors, r.Questions, r.Rereads)
	}
	if s.HasJudge {
		b.WriteString("\n## Judge dimensions (1–5)\n\n| variant |")
		for _, d := range s.Dimensions {
			b.WriteString(" " + d + " |")
		}
		b.WriteString("\n|---|" + strings.Repeat("---|", len(s.Dimensions)) + "\n")
		for _, r := range s.Rows {
			b.WriteString("| " + r.Name + " |")
			for _, d := range s.Dimensions {
				b.WriteString(" " + Num(r.JudgeDims[d]) + " |")
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\n## Checks (pass rate)\n\n| check |")
	for _, r := range s.Rows {
		b.WriteString(" " + r.Name + " |")
	}
	b.WriteString("\n|---|" + strings.Repeat("---|", len(s.Rows)) + "\n")
	for _, name := range s.CheckNames {
		b.WriteString("| " + name + " |")
		for _, r := range s.Rows {
			v, ok := r.CheckPassRate[name]
			if !ok {
				v = -1
			}
			b.WriteString(" " + Pct(v) + " |")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## Cases (judge / checks)\n\n| case |")
	for _, r := range s.Rows {
		b.WriteString(" " + r.Name + " |")
	}
	b.WriteString("\n|---|" + strings.Repeat("---|", len(s.Rows)) + "\n")
	for _, cr := range s.CaseRows {
		b.WriteString("| " + cr.Case.ID + " |")
		for _, cell := range cr.Cells {
			fmt.Fprintf(&b, " %s / %s |", Num(cell.Judge), Pct(cell.CheckRate))
		}
		b.WriteString("\n")
	}
	var failures []string
	for _, r := range s.Runs {
		if r.Error != "" {
			failures = append(failures, fmt.Sprintf("- %s / %s #%d: %s", r.Variant, r.Case, r.Repetition, r.Error))
		}
	}
	if len(failures) > 0 {
		b.WriteString("\n## Errors\n\n" + strings.Join(failures, "\n") + "\n")
	}
	return b.String()
}

// Pct formats a 0..1 share, or "–" for not applicable.
func Pct(v float64) string {
	if v < 0 {
		return "–"
	}
	return fmt.Sprintf("%.0f%%", v*100)
}

// Num formats a score, or "–" for not applicable.
func Num(v float64) string {
	if v < 0 {
		return "–"
	}
	return fmt.Sprintf("%.2f", v)
}

//go:embed report.html.tmpl
var reportFS embed.FS

var reportTemplate = template.Must(template.New("").Funcs(template.FuncMap{
	"pct": Pct,
	"num": Num,
	"heat": func(v float64) template.CSS {
		if v < 0 {
			return "background: var(--na)"
		}
		hue := math.Round(v * 120) // red → green
		return template.CSS(fmt.Sprintf("background: hsl(%v 60%% var(--heat-l))", hue))
	},
	"checkRate": func(row VariantRow, name string) float64 {
		if v, ok := row.CheckPassRate[name]; ok {
			return v
		}
		return -1
	},
	"dim": func(row VariantRow, name string) float64 { return row.JudgeDims[name] },
	"fivePoint": func(v float64) float64 {
		if v < 0 {
			return -1
		}
		return (v - 1) / 4
	},
	"failed": func(r *Run) []Check {
		var out []Check
		for _, c := range r.Checks {
			if c.Status == statusFail {
				out = append(out, c)
			}
		}
		return out
	},
	"shot": func(r *Run, name string) string {
		if r.Browser == nil {
			return ""
		}
		for _, s := range r.Browser.Shots {
			if s.Name == name {
				return s.File
			}
		}
		return ""
	},
	"join": strings.Join,
	"usd":  func(v float64) string { return fmt.Sprintf("$%.4f", v) },
}).ParseFS(reportFS, "report.html.tmpl"))
