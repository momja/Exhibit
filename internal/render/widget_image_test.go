package render

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWidgetImage(t *testing.T) {
	sample, err := os.ReadFile("../../dev/samples/mortgage-calculator/widget.html")
	require.NoError(t, err)
	image, ok := widgetImage(sample)
	require.True(t, ok)
	require.NoError(t, xml.Unmarshal(image, new(struct{})))
	assert.Contains(t, string(image), `<html xmlns="http://www.w3.org/1999/xhtml">`)
	assert.Contains(t, string(image), `viewBox="0 0 32 32"`)
	assert.Contains(t, string(image), "Payment, amortization &amp; total interest")
	assert.Contains(t, string(image), widgetBaseCSS)
	assert.Contains(t, string(image), "@scope (foreignObject)")
	assert.Equal(t, `:where(html):first-child{--label:":root"}/* :root */`,
		widgetImageSelectors(`:ROOT{--label:":root"}/* :root */`))

	for _, body := range []string{
		"", "  ", "<!-- empty -->", "<style>p{color:red}</style>",
		"<script>void 0</script>", "<p onclick='void 0'>value</p>", "<img src='icon.png'>",
		"<p style='background:URL(icon.png)'>image</p>", "<style>@import 'style.css'</style>text",
		"<svg><use href='#shape'/></svg>", "<meta http-equiv='refresh' content='1'>text",
		`<div class="jigsmith-ui-v1">Themed</div>`, "<canvas></canvas>", "<iframe></iframe>", "<form></form>", strings.Repeat("a", maxWidgetImageBytes+1),
	} {
		_, ok := widgetImage([]byte(body))
		assert.False(t, ok, "%.80s", body)
	}
}
