package agenteval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Options controls one run of a suite.
type Options struct {
	// OutDir receives results.json, summary.md, report.html and runs/.
	OutDir string
	PiBin  string
	// Parallel is how many conversations run at once, across all variants.
	Parallel int
	// Repetitions, when positive, overrides the suite's.
	Repetitions int
	// Chromium is the browser to render with: a path, "" to find one, or
	// "off" to skip rendering.
	Chromium string
	// NoJudge skips the model judge even when the suite configures one.
	NoJudge bool
	// KeepWork keeps each variant's instance (database, blobs, agent scratch)
	// under OutDir/.work for debugging; otherwise it is removed.
	KeepWork bool
	// Env looks up API keys; nil means os.Getenv.
	Env func(string) string
	Log io.Writer

	// judge replaces the configured judge; tests use it.
	judge judge
}

// RunSuite executes every (variant, case, repetition) of the suite and writes the
// results. It returns an error only when the run could not start (a missing
// key, no Pi); a conversation that fails is recorded in its Run and the rest
// carry on.
func RunSuite(ctx context.Context, s *Suite, opt Options) (*Results, error) {
	if opt.Env == nil {
		opt.Env = os.Getenv
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	if opt.Parallel <= 0 {
		opt.Parallel = 2
	}
	reps := s.Defaults.Repetitions
	if opt.Repetitions > 0 {
		reps = opt.Repetitions
	}
	if _, err := exec.LookPath(opt.PiBin); err != nil {
		return nil, fmt.Errorf("pi binary %q not found: %w", opt.PiBin, err)
	}
	outDir, err := filepath.Abs(opt.OutDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	// The in-process instances log like a server does. That goes to a file
	// beside the results, where a failed run can be diagnosed, rather than
	// over the progress lines.
	restoreLogs, err := redirectLogs(filepath.Join(outDir, "server.log"))
	if err != nil {
		return nil, err
	}
	defer restoreLogs()
	workDir := filepath.Join(outDir, ".work")
	if !opt.KeepWork {
		defer os.RemoveAll(workDir)
	}

	res := &Results{Suite: s.Name, StartedAt: time.Now().UTC(), GitCommit: gitCommit(), Cases: s.Cases, Judge: s.Judge}

	harnesses := map[string]*harness{}
	defer func() {
		for _, h := range harnesses {
			h.close()
		}
	}()
	for _, v := range s.Variants {
		h, err := newHarness(harnessConfig{PiBin: opt.PiBin, WorkDir: workDir, Env: opt.Env}, s, v)
		if err != nil {
			return nil, err
		}
		harnesses[v.Name] = h
		res.Variants = append(res.Variants, VariantRecord{Variant: v, SystemPrompt: h.systemPrompt})
	}

	j := opt.judge
	if j == nil && s.Judge != nil && !opt.NoJudge {
		pj, err := newPiJudge(opt.PiBin, s, opt.Env)
		if err != nil {
			return nil, err
		}
		j = pj
	}
	if opt.NoJudge {
		j, res.Judge = nil, nil
	}

	var br *browser
	if opt.Chromium != "off" {
		if bin := FindChromium(opt.Chromium); bin == "" {
			fmt.Fprintln(opt.Log, "no Chromium found: skipping the browser pass (set -chromium or CHROMIUM_BIN)")
		} else if br, err = newBrowser(bin, outDir); err != nil {
			fmt.Fprintf(opt.Log, "skipping the browser pass: %v\n", err)
			br = nil
		} else {
			defer br.Close()
		}
	}

	type job struct {
		v   Variant
		c   Case
		rep int
	}
	var jobs []job
	// Interleave variants so a run stopped early still compares them evenly.
	for rep := 1; rep <= reps; rep++ {
		for _, c := range s.Cases {
			for _, v := range s.Variants {
				jobs = append(jobs, job{v, c, rep})
			}
		}
	}
	fmt.Fprintf(opt.Log, "%s: %d conversation(s) — %d variant(s) × %d case(s) × %d repetition(s)\n",
		s.Name, len(jobs), len(s.Variants), len(s.Cases), reps)

	runs := make([]*Run, len(jobs))
	queue := make(chan int)
	var wg sync.WaitGroup
	var logMu sync.Mutex
	done := 0
	for w := 0; w < opt.Parallel; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				jb := jobs[i]
				r := runOne(ctx, harnesses[jb.v.Name], jb.c, jb.rep, outDir, br, j, s.Judge)
				runs[i] = r
				logMu.Lock()
				done++
				fmt.Fprintf(opt.Log, "[%d/%d] %s\n", done, len(jobs), runLine(r))
				logMu.Unlock()
			}
		}()
	}
	for i := range jobs {
		if ctx.Err() != nil {
			break
		}
		queue <- i
	}
	close(queue)
	wg.Wait()
	for _, r := range runs {
		if r != nil {
			res.Runs = append(res.Runs, r)
		}
	}
	res.Duration = time.Since(res.StartedAt).Seconds()
	if err := WriteResults(outDir, res); err != nil {
		return res, err
	}
	return res, nil
}

// runOne runs and scores one conversation, writing its files as it goes.
func runOne(ctx context.Context, h *harness, c Case, rep int, outDir string, br *browser, j judge, judging *Judging) *Run {
	rel := filepath.Join("runs", h.variant.Name, c.ID, fmt.Sprintf("r%d", rep))
	dir := filepath.Join(outDir, rel)
	r := &Run{Variant: h.variant.Name, Case: c.ID, Repetition: rep, Dir: filepath.ToSlash(rel), StartedAt: time.Now().UTC()}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.Error = err.Error()
		return r
	}
	defer func() { writeJSON(filepath.Join(dir, "run.json"), r) }()

	conv, err := h.converse(ctx, c)
	r.Duration = time.Since(r.StartedAt).Seconds()
	if conv != nil {
		r.Process, r.Reply = conv.Process, conv.Reply
		writeEvents(filepath.Join(dir, "events.jsonl"), conv.Events)
		if conv.Reply != "" {
			_ = os.WriteFile(filepath.Join(dir, "reply.md"), []byte(conv.Reply+"\n"), 0o644)
		}
	}
	if err != nil {
		r.Error = err.Error()
		if conv == nil || conv.Source == "" {
			return r
		}
	}
	r.ArtifactID, r.Title, r.SourceSize, r.HasWidget = conv.ArtifactID, conv.Title, len(conv.Source), conv.Widget != ""
	_ = os.WriteFile(filepath.Join(dir, "artifact.html"), []byte(conv.Source), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "export.html"), conv.Export, 0o644)
	if conv.Widget != "" {
		_ = os.WriteFile(filepath.Join(dir, "widget.html"), []byte(conv.Widget), 0o644)
	}

	r.Checks = runChecks(c, conv)
	r.Consistency = measureConsistency(parseDocument(conv.Source))

	var shots []string
	if br != nil {
		r.Browser = br.render(ctx, outDir, rel, r.HasWidget)
		r.Checks = append(r.Checks, browserChecks(r.Browser)...)
		for _, s := range r.Browser.Shots {
			if !strings.HasPrefix(s.Name, "widget") {
				shots = append(shots, filepath.Join(outDir, s.File))
			}
		}
	}
	if j != nil {
		if judging != nil && judging.Screenshots != nil && !*judging.Screenshots {
			shots = nil
		}
		in := judgeInput{Case: c, Reply: conv.Reply, SourceFile: filepath.Join(dir, "artifact.html"), Screenshots: shots}
		if r.HasWidget {
			in.WidgetFile = filepath.Join(dir, "widget.html")
		}
		r.Judgement = j.Judge(ctx, in)
	}
	return r
}

func runLine(r *Run) string {
	head := fmt.Sprintf("%s / %s #%d", r.Variant, r.Case, r.Repetition)
	if r.Error != "" && r.SourceSize == 0 {
		return head + " — failed: " + r.Error
	}
	line := fmt.Sprintf("%s — %.0fs, %d tool call(s), $%.4f", head, r.Duration, r.Process.TotalToolCalls(), r.Process.CostUSD)
	if rate := r.CheckRate(); rate >= 0 {
		line += fmt.Sprintf(", checks %.0f%%", rate*100)
	}
	if r.Judgement != nil {
		if r.Judgement.Error != "" {
			line += ", judge failed: " + r.Judgement.Error
		} else {
			line += fmt.Sprintf(", judge %.2f", r.Judgement.Overall)
		}
	}
	if r.Error != "" {
		line += " (" + r.Error + ")"
	}
	return line
}

func writeEvents(path string, events [][]byte) {
	var b bytes.Buffer
	for _, ev := range events {
		b.Write(bytes.TrimSpace(ev))
		b.WriteByte('\n')
	}
	_ = os.WriteFile(path, b.Bytes(), 0o644)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func redirectLogs(path string) (func(), error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	prevSlog, prevLog := slog.Default(), log.Writer()
	slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelInfo})))
	log.SetOutput(f)
	return func() {
		slog.SetDefault(prevSlog)
		log.SetOutput(prevLog)
		f.Close()
	}, nil
}

func gitCommit() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
