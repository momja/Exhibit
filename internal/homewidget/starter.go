package homewidget

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"slices"
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
)

// Starters use the same public document format as agent and editor saves.
// The client can choose only a listed design, never supply template code.
//
//go:embed starters/*.html examples/*.json
var starterFiles embed.FS

type Starter struct {
	Kind    string   `json:"kind"`
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	Goal    int      `json:"goal,omitempty"`
	Styles  []string `json:"styles"`
}

var starters = []Starter{
	{"daily", messages.Text(messages.EnglishUS, "server.homewidget.starter.water"), messages.Text(messages.EnglishUS, "server.homewidget.starter.waterSummary"), 8, []string{"ring", "bar"}},
	{"checklist", messages.Text(messages.EnglishUS, "server.homewidget.starter.checklist"), messages.Text(messages.EnglishUS, "server.homewidget.starter.checklistSummary"), 0, []string{}},
	{"reading", messages.Text(messages.EnglishUS, "server.homewidget.starter.reading"), messages.Text(messages.EnglishUS, "server.homewidget.starter.readingSummary"), 0, []string{"bar", "ring"}},
	{"trend", messages.Text(messages.EnglishUS, "server.homewidget.starter.runLog"), messages.Text(messages.EnglishUS, "server.homewidget.starter.runLogSummary"), 0, []string{"bar", "line"}},
}

func Starters() []Starter { return slices.Clone(starters) }

type StarterInput struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Style string `json:"style,omitempty"`
	Goal  int    `json:"goal,omitempty"`
}

type StarterContent struct {
	Title, Source, Document string
	Definition              *Definition
}

func BuildStarter(input StarterInput) (StarterContent, error) {
	var result StarterContent
	i := slices.IndexFunc(starters, func(x Starter) bool { return x.Kind == input.Kind })
	if i < 0 {
		return result, errors.New(messages.Text(messages.EnglishUS, "server.homewidget.starter.unknownTemplate"))
	}
	design := starters[i]
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" {
		input.Title = design.Title
	}
	if input.Style != "" && !slices.Contains(design.Styles, input.Style) {
		return result, errors.New(messages.Text(messages.EnglishUS, "server.homewidget.starter.unknownStyle"))
	}
	if input.Goal == 0 {
		input.Goal = design.Goal
	}
	if design.Goal == 0 && input.Goal != 0 || input.Goal < 0 || input.Goal > 100 {
		return result, errors.New(messages.Text(messages.EnglishUS, "server.homewidget.starter.goalRange"))
	}
	raw, err := starterFiles.ReadFile("examples/" + design.Kind + ".json")
	if err != nil {
		return result, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return result, err
	}
	doc["title"] = input.Title
	if input.Goal != 0 {
		doc["bindings"].(map[string]any)["goal"].(map[string]any)["default"] = input.Goal
	}
	for _, value := range doc["components"].(map[string]any) {
		c := value.(map[string]any)
		if input.Style != "" && (c["kind"] == "progress" || c["kind"] == "chart" && !slices.Contains(design.Styles, "ring")) {
			c["style"] = input.Style
		}
	}
	raw, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return result, err
	}
	d, err := Parse(raw)
	if err != nil {
		return result, err
	}
	page, err := template.ParseFS(starterFiles, "starters/page.html", "starters/"+design.Kind+".html")
	if err != nil {
		return result, err
	}
	var source bytes.Buffer
	if err = page.Execute(&source, input); err != nil {
		return result, err
	}
	return StarterContent{Title: d.Title, Source: source.String(), Document: string(raw), Definition: d}, nil
}
