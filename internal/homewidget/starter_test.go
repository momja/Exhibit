package homewidget

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStarterConfiguration(t *testing.T) {
	for _, s := range Starters() {
		for _, style := range append([]string{""}, s.Styles...) {
			input := StarterInput{Kind: s.Kind, Title: "</title><script>unsafe()</script>", Style: style, Goal: s.Goal}
			starter, err := BuildStarter(input)
			require.NoError(t, err)
			require.NotContains(t, starter.Source, "<script>unsafe()")
			require.NotContains(t, starter.Source, "ZgotmplZ")
			require.Contains(t, starter.Source, "addEventListener('storage'")
			require.Contains(t, starter.Source, "localStorage.setItem")
			require.True(t, strings.HasPrefix(starter.Source, "<!doctype html>"))
			require.Equal(t, input.Title, starter.Definition.Title)
			_, err = starter.Definition.Project(nil, options())
			require.NoError(t, err)
		}
	}
	for _, input := range []StarterInput{{Kind: "daily", Goal: -4}, {Kind: "trend", Style: "ring"}, {Kind: "reading", Goal: 10}} {
		_, err := BuildStarter(input)
		require.Error(t, err)
	}
}
