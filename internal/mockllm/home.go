package mockllm

import (
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/momja/Jigsmith/internal/homewidget"
)

// These fixtures are model outputs, outside both the app's template list and
// the production engine. All state and document writes go through Pi's tools.
//
//go:embed fixtures/savings.html
var savingsApp string

//go:embed fixtures/savings.json
var savingsWidget string

func homeCall(name string, args map[string]any) (turnPlan, bool) {
	if args == nil {
		args = map[string]any{}
	}
	return turnPlan{kind: "tool", toolName: name, toolArgs: args}, true
}
func homeReply(text string) (turnPlan, bool) { return turnPlan{kind: "text", text: text}, true }

func homePlan(messages []chatMessage, system, prompt, source string, bound bool) (turnPlan, bool) {
	oneShot := strings.Contains(system, "exactly one job, to build a native Home Screen")
	lower := strings.ToLower(prompt)
	water := strings.Contains(lower, "water") && (strings.Contains(lower, "glass") || strings.Contains(lower, "tracker"))
	goal := strings.Contains(lower, "goal") && (strings.Contains(lower, "ten") || strings.Contains(lower, "10"))
	savings := strings.Contains(lower, "savings") && strings.Contains(lower, "deposit")
	if !oneShot && !water && !goal && !savings && !strings.Contains(lower, "home screen") {
		return turnPlan{}, false
	}
	// Only a result from this turn can satisfy a read or confirm a write.
	results := map[string]string{}
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role == "user" {
			break
		}
		if m.Role == "tool" {
			// The mock deliberately reuses its tool-call ID. Resolve at the result,
			// before a later turn can shadow its name.
			name := toolNameFor(messages[:i], m.ToolCallID)
			if _, repeated := results[name]; repeated {
				return homeReply("The operation repeated. Review the current tool and try again.")
			}
			results[name], _ = textOf(m.Content)
		}
	}
	if saved, ok := results["set_home_widget"]; ok {
		if !strings.Contains(saved, "Saved the Home Screen definition.") {
			return homeReply("The widget save was not confirmed. Compare the current definition before trying again.")
		}
		if goal {
			return homeReply("I set the daily goal to ten glasses and added the last seven days to the medium widget. Your progress is still there.")
		}
		return homeReply("I saved the Home Screen widget. Preview it and review its access in Jigsmith on your device.")
	}
	if result, ok := results["create_artifact"]; ok && !strings.HasPrefix(result, "Created artifact ") {
		return homeReply("The new tool could not be saved.")
	}
	if !bound && !oneShot && results["create_artifact"] == "" {
		if savings {
			return homeCall("create_artifact", map[string]any{"title": "Savings", "body": savingsApp})
		}
		if water {
			starter, err := homewidget.BuildStarter(homewidget.StarterInput{Kind: "daily"})
			if err == nil {
				return homeCall("create_artifact", map[string]any{"title": starter.Title, "body": starter.Source})
			}
		}
		return homeReply("Choose a tool first or describe a new tracker.")
	}
	if source == "" && results["create_artifact"] == "" {
		if _, read := results["get_artifact"]; read {
			return homeReply("I could not read the source.")
		}
		return homeCall("get_artifact", nil)
	}
	// The web creation flow first commits an inert page, then submits the
	// user's brief on that same artifact. Never replace an existing tool.
	placeholder := !oneShot && strings.Contains(prompt, "Build this artifact, replacing the placeholder page.") &&
		strings.Contains(source, "<title>Waiting for its first build</title>") && (water || savings)
	if placeholder {
		if saved, ok := results["write_artifact"]; ok {
			if !strings.HasPrefix(saved, "Updated artifact ") {
				return homeReply("The tool changed before I could save it. Check the current version.")
			}
			source = ""
		} else if savings {
			return homeCall("write_artifact", map[string]any{"body": savingsApp})
		} else {
			starter, err := homewidget.BuildStarter(homewidget.StarterInput{Kind: "daily"})
			if err != nil {
				return homeReply("I couldn't build the daily tracker.")
			}
			return homeCall("write_artifact", map[string]any{"body": starter.Source})
		}
	}
	design := ""
	switch {
	case strings.Contains(source, "jigsmith.reading-list.v1"):
		design = "reading"
	case strings.Contains(source, "jigsmith.run-tracker.v1"):
		design = "trend"
	case strings.Contains(source, "checklist.v1"):
		design = "checklist"
	case strings.Contains(source, "savings.v1") || savings && source == "":
		design = "savings"
	case strings.Contains(source, "water.v1") || water && source == "":
		design = "daily"
	default:
		return homeReply("I can’t identify a compatible saved-data format in this tool. Open the full tool to check its storage before creating a widget.")
	}
	state, read := results["get_state"]
	if !read {
		return homeCall("get_state", nil)
	}
	if saved, wrote := results["set_state"]; wrote {
		if !strings.HasPrefix(saved, "Set state key ") {
			return homeReply("The saved data changed. Check the current values and try again.")
		}
	} else if !oneShot {
		if design == "savings" && (results["create_artifact"] != "" || placeholder) && strings.Contains(state, "(no state stored") {
			return homeCall("set_state", map[string]any{"key": "savings.v1", "value": `{"deposits":[],"goal":500}`})
		}
		if goal && design == "daily" {
			original := map[string]json.RawMessage{}
			if _, data, has := strings.Cut(state, "--- key: \"water.v1\" ---\n"); has {
				if json.NewDecoder(strings.NewReader(data)).Decode(&original) != nil || original == nil {
					return homeReply("I could not read the current daily counts.")
				}
			} else if !strings.Contains(state, "(no state stored") {
				return homeReply("Check the tracker’s saved format first.")
			}
			original["goal"] = json.RawMessage("10")
			value, _ := json.Marshal(original)
			return homeCall("set_state", map[string]any{"key": "water.v1", "value": string(value)})
		}
	}
	existing, read := results["get_home_widget"]
	if !read {
		return homeCall("get_home_widget", nil)
	}
	var doc string
	if _, current, has := strings.Cut(existing, "current Home Screen JSON:\n\n"); has {
		doc = current
	} else if !strings.Contains(existing, "no Home Screen widget yet") {
		return homeReply("The source changed. Check the current version before trying again.")
	} else if design == "savings" {
		doc = savingsWidget
	} else {
		starter, err := homewidget.BuildStarter(homewidget.StarterInput{Kind: design})
		if err != nil {
			return homeReply("I couldn’t build a compatible definition.")
		}
		doc = starter.Document
	}
	if goal || strings.Contains(lower, "ring") || strings.Contains(lower, "line chart") {
		var data map[string]any
		if json.Unmarshal([]byte(doc), &data) != nil {
			return homeReply("Check the current widget in the editor first.")
		}
		components, _ := data["components"].(map[string]any)
		if goal && design == "daily" {
			layouts, _ := data["layouts"].(map[string]any)
			if layouts == nil || components["days"] == nil || components["ring"] == nil || components["plus"] == nil {
				return homeReply("The saved layout needs a manual check before changing its chart.")
			}
			layouts["medium"] = []string{"ring", "days", "plus"}
		}
		for _, v := range components {
			c, _ := v.(map[string]any)
			if c["kind"] == "progress" && strings.Contains(lower, "ring") {
				c["style"] = "ring"
			}
			if c["kind"] == "chart" && strings.Contains(lower, "line chart") {
				c["style"] = "line"
			}
		}
		encoded, _ := json.MarshalIndent(data, "", "  ")
		doc = string(encoded)
	}
	return homeCall("set_home_widget", map[string]any{"body": doc})
}
