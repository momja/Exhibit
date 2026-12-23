package api

// helpTipView is the helpTip partial's complete input: one idea a person needs
// before a control makes sense, told as an opening sentence, a few titled
// points and an optional closing note. The feature supplies the words. The
// partial, help-tip.js and components.css own everything else.
type helpTipView struct {
	ID     string // names the dialog, and the browser's memory of having shown it
	Icon   string
	Title  string
	Intro  string
	Note   string // may be empty
	Points []helpTipPoint
}

type helpTipPoint struct {
	Icon  string
	Title string
	Copy  string
}

// helpTipButtonView is an info button that opens a help tip rendered elsewhere on
// the page. The label names it for screen readers and on hover.
type helpTipButtonView struct {
	TipID string
	Label string
}

// The constructors are template functions, so a tip's copy stays in the
// template beside the feature it explains.

func newHelpTipView(id, icon, title, intro, note string, points ...helpTipPoint) helpTipView {
	return helpTipView{ID: id, Icon: icon, Title: title, Intro: intro, Note: note, Points: points}
}

func newHelpTipPoint(icon, title, text string) helpTipPoint {
	return helpTipPoint{Icon: icon, Title: title, Copy: text}
}

func newHelpTipButtonView(tipID, label string) helpTipButtonView {
	return helpTipButtonView{TipID: tipID, Label: label}
}
