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
	assert.Contains(t, string(image), "<![CDATA[@scope (foreignObject)")
	assert.Equal(t, `:where(html):first-child{--label:":root"}/* :root */`,
		widgetImageSelectors(`:ROOT{--label:":root"}/* :root */`))

	for _, body := range []string{
		"", "  ", "<!-- empty -->", "<style>p{color:red}</style>",
		"<script>void 0</script>", "<p onclick='void 0'>value</p>", "<img src='icon.png'>",
		"<p style='background:URL(icon.png)'>image</p>", "<style>@import 'style.css'</style>text",
		`<style>p::before{content:"]]>"}</style><p>Note</p>`,
		"<style>html{font-size:10px}body{font-size:2rem}</style>Balance",
		"<style>body{height:auto;background:#222;color:white}</style>Balance",
		"<style>body{display:none}:scope>body{display:block}</style>Balance",
		"<style>:SCOPE>body{color:red}</style>Balance",
		"<style>div,body{width:40%}</style><div>Balance</div>",
		"<style>@media(screen){body{margin:20px}}</style>Balance",
		"<style>body{height:var(--size)}</style>Balance",
		"<style>html{padding:5px}</style>Balance",
		"<style>.card{height:auto}</style><body class=card>Balance</body>",
		"<body style='height:auto;background:#222'>Balance</body>",
		"<style>@scope(body){p{color:white}}</style><p>Balance</p>",
		"<div style='line-height:1.25rlh'>value</div>", "<svg width='3rem'></svg>",
		"<style>html{color-scheme:var(--theme)}</style>value", "<html style='color-scheme:dark'>value</html>",
		"<style>@media(print){:root{color-scheme:dark}}</style>value",
		"<style media='print'>html{color-scheme:dark}</style>value",
		"<style>:root{color-scheme:dark}html{color-scheme:light}</style>value",
		"<svg><use href='#shape'/></svg>", "<meta http-equiv='refresh' content='1'>text",
		`<div class="jigsmith-ui-v1">Themed</div>`, "<canvas></canvas>", "<iframe></iframe>", "<form></form>", strings.Repeat("a", maxWidgetImageBytes+1),
	} {
		_, ok := widgetImage([]byte(body))
		assert.False(t, ok, "%.80s", body)
	}
}
