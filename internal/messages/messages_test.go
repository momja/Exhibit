package messages

import (
	"html/template"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// These exercise the lookup with stand-in entries, so a test of plural rules
// or escaping never depends on what the shipped copy happens to say.
func withEntries(t *testing.T, entries map[string]entry) {
	t.Helper()
	saved := english
	english = make(map[string]entry, len(saved)+len(entries))
	for key, e := range saved {
		english[key] = e
	}
	for key, e := range entries {
		english[key] = e
	}
	t.Cleanup(func() { english = saved })
}

func TestTextFillsNamedValuesInAnyOrder(t *testing.T) {
	withEntries(t, map[string]entry{"test.reordered": {text: "{connection} for {artifact}"}})
	assert.Equal(t, "Calendar for Planner",
		Text(EnglishUS, "test.reordered", "artifact", "Planner", "connection", "Calendar"))
}

func TestTextChoosesThePluralFormByTheLocalesRules(t *testing.T) {
	var e entry
	assert.NoError(t, e.UnmarshalJSON([]byte(`{"=0":"no files","one":"{count} file","other":"{count} files"}`)))
	withEntries(t, map[string]entry{"test.files": e})
	assert.Equal(t, "no files", Text(EnglishUS, "test.files", "count", 0))
	assert.Equal(t, "1 file", Text(EnglishUS, "test.files", "count", 1))
	assert.Equal(t, "2 files", Text(EnglishUS, "test.files", "count", 2))
	assert.Equal(t, "1,234 files", Text(EnglishUS, "test.files", "count", int64(1234)),
		"a count is a quantity, so it takes the locale's grouping")
}

func TestPluralEntriesRequireAnOtherForm(t *testing.T) {
	var e entry
	assert.Error(t, e.UnmarshalJSON([]byte(`{"one":"{count} file","description":"d"}`)))
	assert.Error(t, e.UnmarshalJSON([]byte(`{"other":"x","several":"y","description":"d"}`)))
}

func TestEntriesAreObjects(t *testing.T) {
	var e entry
	assert.Error(t, e.UnmarshalJSON([]byte(`"bare text"`)), "a bare string has nowhere to describe itself")
	assert.Error(t, e.UnmarshalJSON([]byte(`{"message":"x","other":"y","description":"d"}`)))
	assert.NoError(t, e.UnmarshalJSON([]byte(`{"message":"Open","description":"Button that opens the tool."}`)))
	assert.Equal(t, "Open", e.text)
	assert.Equal(t, "Button that opens the tool.", e.description)
}

func TestHTMLEscapesTextAndValuesButKeepsMarkupValues(t *testing.T) {
	withEntries(t, map[string]entry{"test.rich": {text: "<em>Delete</em> {name} & {mark}?<script>"}})
	got := HTML(EnglishUS, "test.rich", "name", "<b>x</b>", "mark", template.HTML("<strong>y</strong>"))
	assert.Equal(t, template.HTML("<em>Delete</em> &lt;b&gt;x&lt;/b&gt; &amp; <strong>y</strong>?&lt;script&gt;"), got)
}

func TestTextLeavesMarkupInPlainTextAlone(t *testing.T) {
	withEntries(t, map[string]entry{"test.plain": {text: "{name} wins"}})
	assert.Equal(t, "<b> wins", Text(EnglishUS, "test.plain", "name", "<b>"),
		"plain text is escaped by whatever renders it, never twice")
}

func TestAnUnknownKeyOrValueIsVisible(t *testing.T) {
	assert.Equal(t, "test.missing", Text(EnglishUS, "test.missing"))
	withEntries(t, map[string]entry{"test.partial": {text: "Hello {name}"}})
	assert.Equal(t, "Hello {name}", Text(EnglishUS, "test.partial"))
}

func TestBracesThatAreNotPlaceholdersAreText(t *testing.T) {
	withEntries(t, map[string]entry{"test.json": {text: `send {"confirm": "{phrase}"}`}})
	assert.Equal(t, `send {"confirm": "yes"}`, Text(EnglishUS, "test.json", "phrase", "yes"))
}

func TestValuesArePairs(t *testing.T) {
	assert.Panics(t, func() { Text(EnglishUS, "test.missing", "name") })
	assert.Panics(t, func() { Text(EnglishUS, "test.missing", 1, "x") })
}

func TestDateUsesTheLocalesStyles(t *testing.T) {
	at := time.Date(2026, time.March, 4, 15, 5, 0, 0, time.FixedZone("X", 3600))
	assert.Equal(t, "Mar 4, 2026 15:05", Date(EnglishUS, at, DateTime))
	assert.Equal(t, "Mar 4, 2026 · 14:05 UTC", Date(EnglishUS, at, DateTimeUTC))
	assert.Equal(t, "March 4", Date(EnglishUS, at, MonthDay))
	assert.Equal(t, "March 2026", Date(EnglishUS, at, MonthYear))
	assert.Equal(t, "Mar 4, 15:05", Date(EnglishUS, at, MonthDayTime))
}

func TestUnshippedLocalesReadEnglish(t *testing.T) {
	withEntries(t, map[string]entry{"test.hi": {text: "Hi"}})
	assert.Equal(t, "Hi", Text(Locale("fr-FR"), "test.hi"))
}

// Sizes keep the IEC units main always printed, so an operator's `du -h` and
// the page agree, and take the locale's number formatting.
func TestBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{1023, "1,023 B"},
		{4096, "4.0 KiB"},
		{5 << 30, "5.0 GiB"},
		{1536 << 20, "1.5 GiB"},
		{-2048, "-2.0 KiB"},
	} {
		if got := Bytes(EnglishUS, tc.n); got != tc.want {
			t.Errorf("Bytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}
