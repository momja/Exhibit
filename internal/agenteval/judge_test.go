package agenteval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseJudgementReadsAFencedReply(t *testing.T) {
	reply := "Here is my grading:\n```json\n" + `{"prompt_adherence":{"score":5,"reason":"all"},"functionality":{"score":4,"reason":"ok"},
"ui_consistency":{"score":3,"reason":"mixed"},"visual_quality":{"score":4,"reason":"fine"},
"requirements":[{"requirement":"Adds a glass","met":true,"reason":"button"},{"requirement":"Shows history.","met":false,"reason":"no"}],
"summary":"Good."}` + "\n```"
	var j Judgement
	require.NoError(t, parseJudgement(reply, []string{"adds a glass", "Shows history"}, &j))
	assert.Len(t, j.Dimensions, 4)
	assert.InDelta(t, (5+4+3+4-4)/16.0, j.Overall, 0.001)
	assert.Equal(t, 0.5, j.RequirementsMet)
	assert.Equal(t, "Good.", j.Summary)
}

// A judge that rewords the requirements is matched by position, and one that
// invents extra met requirements cannot raise the share.
func TestRequirementsAreCountedAgainstTheCase(t *testing.T) {
	dims := `"prompt_adherence":{"score":3},"functionality":{"score":3},"ui_consistency":{"score":3},"visual_quality":{"score":3}`
	var reworded Judgement
	require.NoError(t, parseJudgement(`{`+dims+`,"requirements":[{"requirement":"A","met":true},{"requirement":"B","met":false}]}`,
		[]string{"first thing", "second thing"}, &reworded))
	assert.Equal(t, 0.5, reworded.RequirementsMet)

	var invented Judgement
	require.NoError(t, parseJudgement(`{`+dims+`,"requirements":[{"requirement":"x","met":true},{"requirement":"y","met":true},{"requirement":"z","met":true}]}`,
		[]string{"real one"}, &invented))
	assert.Equal(t, 0.0, invented.RequirementsMet)
}

func TestParseJudgementRefusesMissingScores(t *testing.T) {
	var j Judgement
	assert.Error(t, parseJudgement("I liked it", nil, &j))
	assert.Error(t, parseJudgement(`{"prompt_adherence":{"score":9}}`, nil, &j))
}

func TestLastAssistantTextReadsPiJSONMode(t *testing.T) {
	stream := []byte(`{"type":"session"}
{"type":"message_end","message":{"role":"user","content":"hi"}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"{\"a\":1}"}],"usage":{"cost":{"total":0.002}}}}
`)
	text, cost, perr := lastAssistantText(stream)
	assert.Equal(t, `{"a":1}`, text)
	assert.InDelta(t, 0.002, cost, 1e-9)
	assert.Empty(t, perr)

	_, _, perr = lastAssistantText([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"401"}}`))
	assert.Equal(t, "401", perr)
}

// The judge reads the widget too: without it, it took every reply that
// mentioned a widget for an overclaim.
func TestJudgeMessageNamesTheWidgetAndTheSeed(t *testing.T) {
	in := judgeInput{Case: Case{Prompt: "Add Cleo"}, SourceFile: "/r/artifact.html", WidgetFile: "/r/widget.html"}
	msg := judgeMessage(in)
	assert.Contains(t, msg, "gallery widget")
	assert.Contains(t, msg, "widget.html")
	assert.NotContains(t, msg, "already had this tool")

	in.WidgetFile = ""
	in.Case.Seed = &Seed{Source: "seeds/water/source.html"}
	msg = judgeMessage(in)
	assert.Contains(t, msg, "It has no gallery widget.")
	assert.Contains(t, msg, "already had this tool")
}
