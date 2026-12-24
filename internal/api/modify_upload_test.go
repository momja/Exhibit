package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type modifyTestFile struct {
	name        string
	contentType string
	data        []byte
}

type modifyTestPart struct {
	name        string
	filename    string
	contentType string
	data        []byte
}

func modifyTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(20 + x*40), G: uint8(30 + y*40), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func modifyTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 250, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}))
	return buf.Bytes()
}

func modifyTestRawMultipart(t *testing.T, parts []modifyTestPart) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, item := range parts {
		header := make(textproto.MIMEHeader)
		disposition := `form-data; name="` + item.name + `"`
		if item.filename != "" {
			disposition += `; filename="` + item.filename + `"`
		}
		header.Set("Content-Disposition", disposition)
		if item.contentType != "" {
			header.Set("Content-Type", item.contentType)
		}
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write(item.data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return body.Bytes(), writer.FormDataContentType()
}

func modifyTestMultipart(t *testing.T, request any, files []modifyTestFile, includeRequest bool) ([]byte, string) {
	t.Helper()
	var parts []modifyTestPart
	if includeRequest {
		raw, ok := request.([]byte)
		if !ok {
			text, isText := request.(string)
			if isText {
				raw = []byte(text)
			} else {
				var err error
				raw, err = json.Marshal(request)
				require.NoError(t, err)
			}
		}
		parts = append(parts, modifyTestPart{name: "request", data: raw})
	}
	for _, file := range files {
		parts = append(parts, modifyTestPart{
			name: "files", filename: file.name, contentType: file.contentType, data: file.data,
		})
	}
	return modifyTestRawMultipart(t, parts)
}

func parseModifyUploadHTTP(t *testing.T, body []byte, contentType string) (*modifyUpload, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	return parseModifyUpload(req, messages.EnglishUS)
}

func modifyTestMarkImages(t *testing.T, n int) []map[string]string {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString(modifyTestPNG(t, 1, 1))
	images := make([]map[string]string, 0, n)
	for i := 0; i < n; i++ {
		images = append(images, map[string]string{"data": encoded, "mime_type": "image/png"})
	}
	return images
}

func TestParseModifyUploadValidatesRequestFilesAndReferences(t *testing.T) {
	pngData := modifyTestPNG(t, 2, 2)
	request := map[string]any{
		"message":             "Use these files",
		"time_zone":           "UTC",
		"snippets":            []string{`<button id="go">Go</button>`},
		"attachment_revision": 7,
		"attachments": []any{
			map[string]any{"id": "saved-1"},
			map[string]any{"file": 0},
			map[string]any{"id": "saved-2"},
			map[string]any{"file": 1},
			map[string]any{"file": 2},
			map[string]any{"file": 3},
		},
	}
	body, contentType := modifyTestMultipart(t, request, []modifyTestFile{
		{name: "shot.png", contentType: "image/png", data: pngData},
		{name: "notes.txt", data: []byte("hello\n")},
		{name: "rows.csv", contentType: "application/vnd.ms-excel; charset=UTF-8", data: []byte("a,b\n1,2\n")},
		{name: "config.json", contentType: "application/json", data: []byte(`{"a":1}`)},
	}, true)
	upload, err := parseModifyUploadHTTP(t, body, contentType)
	require.NoError(t, err)
	assert.Equal(t, uint64(7), upload.Revision)
	assert.Equal(t, "Use these files", upload.Request.Message)
	assert.Equal(t, "UTC", upload.Request.TimeZone)
	assert.Equal(t, []string{`<button id="go">Go</button>`}, upload.Request.Snippets)
	assert.Empty(t, upload.MarkImages)
	assert.Equal(t, []modifyAttachmentReference{
		{ID: "saved-1"}, {IsFile: true, FileIndex: 0}, {ID: "saved-2"},
		{IsFile: true, FileIndex: 1}, {IsFile: true, FileIndex: 2}, {IsFile: true, FileIndex: 3},
	}, upload.References)
	require.Len(t, upload.Files, 4)
	assert.Equal(t, "image/png", upload.Files[0].MIMEType)
	assert.Equal(t, pngData, upload.Files[0].Data)
	assert.Equal(t, int64(len(pngData)), upload.Files[0].RawImageBytes)
	assert.Equal(t, "text/plain", upload.Files[1].MIMEType)
	assert.Equal(t, "text/csv", upload.Files[2].MIMEType)
	assert.Equal(t, "application/json", upload.Files[3].MIMEType)
	assert.NotZero(t, upload.Fingerprint)

	clearBody, clearType := modifyTestMultipart(t, map[string]any{
		"message": "clear", "attachment_revision": 0, "attachments": []any{},
	}, nil, true)
	cleared, err := parseModifyUploadHTTP(t, clearBody, clearType)
	require.NoError(t, err)
	assert.Zero(t, cleared.Revision)
	assert.Empty(t, cleared.References)
	assert.Empty(t, cleared.Files)

	aliasBody, aliasType := modifyTestMultipart(t, map[string]any{
		"message": "aliases", "attachment_revision": 0,
		"attachments": []any{map[string]any{"file": 0}, map[string]any{"file": 1}, map[string]any{"file": 2}},
	}, []modifyTestFile{
		{name: "rows.csv", contentType: "application/vnd.ms-excel", data: []byte("a,b\n1,2\n")},
		{name: "note.md", contentType: "text/x-markdown", data: []byte("# Title")},
		{name: "photo.jpg", contentType: "image/jpg", data: modifyTestJPEG(t)},
	}, true)
	aliases, err := parseModifyUploadHTTP(t, aliasBody, aliasType)
	require.NoError(t, err)
	require.Len(t, aliases.Files, 3)
	assert.Equal(t, "text/csv", aliases.Files[0].MIMEType)
	assert.Equal(t, "text/markdown", aliases.Files[1].MIMEType)
	assert.Equal(t, "image/jpeg", aliases.Files[2].MIMEType)
}

func TestParseModifyUploadRequiresExplicitAttachmentsAndMapsParts(t *testing.T) {
	validPNG := modifyTestPNG(t, 1, 1)
	validFile := modifyTestFile{name: "ok.png", contentType: "image/png", data: validPNG}
	base := map[string]any{"message": "hi", "attachment_revision": 0, "attachments": []any{map[string]any{"file": 0}}}

	for _, tc := range []struct {
		name string
		body func(t *testing.T) ([]byte, string)
		want string
	}{
		{"non multipart", func(t *testing.T) ([]byte, string) {
			return []byte(`{"message":"hi"}`), "application/json"
		}, "invalid"},
		{"missing request", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, nil, []modifyTestFile{validFile}, false)
		}, "invalid"},
		{"duplicate request", func(t *testing.T) ([]byte, string) {
			req, _ := json.Marshal(base)
			return modifyTestRawMultipart(t, []modifyTestPart{
				{name: "request", data: req}, {name: "request", data: req},
				{name: "files", filename: validFile.name, contentType: validFile.contentType, data: validFile.data},
			})
		}, "invalid"},
		{"unknown part", func(t *testing.T) ([]byte, string) {
			req, _ := json.Marshal(base)
			return modifyTestRawMultipart(t, []modifyTestPart{
				{name: "request", data: req}, {name: "other", data: []byte("x")},
			})
		}, "invalid"},
		{"trailing request JSON", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":0,"attachments":[]} {}`, []modifyTestFile{}, true)
		}, "invalid"},
		{"missing revision", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachments": []any{}}, nil, true)
		}, "attachment_revision"},
		{"null revision", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":null,"attachments":[]}`, nil, true)
		}, "attachment_revision"},
		{"negative revision", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": -1, "attachments": []any{}}, nil, true)
		}, "attachment_revision"},
		{"fractional revision", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":1.5,"attachments":[]}`, nil, true)
		}, "attachment_revision"},
		{"missing attachments", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0}, nil, true)
		}, "attachments"},
		{"null attachments", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":0,"attachments":null}`, nil, true)
		}, "attachments"},
		{"object attachments", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":0,"attachments":{}}`, nil, true)
		}, "attachments"},
		{"entry with both keys", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"id": "a", "file": 0}}}, []modifyTestFile{validFile}, true)
		}, "attachments"},
		{"entry with neither key", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"other": 1}}}, nil, true)
		}, "attachments"},
		{"empty saved id", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"id": ""}}}, nil, true)
		}, "attachments"},
		{"file null", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, `{"message":"hi","attachment_revision":0,"attachments":[{"file":null}]}`, nil, true)
		}, "attachments"},
		{"file out of range", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"file": 1}}}, []modifyTestFile{validFile}, true)
		}, "attachments"},
		{"duplicate saved id", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"id": "same"}, map[string]any{"id": "same"}}}, nil, true)
		}, "more than once"},
		{"duplicate file reference", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{map[string]any{"file": 0}, map[string]any{"file": 0}}}, []modifyTestFile{validFile}, true)
		}, "same uploaded file"},
		{"unused file", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": []any{}}, []modifyTestFile{validFile}, true)
		}, "not used"},
		{"too many attachments", func(t *testing.T) ([]byte, string) {
			attachments := make([]any, maxModifyUploadFiles+1)
			for i := range attachments {
				attachments[i] = map[string]any{"id": string(rune('a' + i))}
			}
			return modifyTestMultipart(t, map[string]any{"message": "hi", "attachment_revision": 0,
				"attachments": attachments}, nil, true)
		}, "At most"},
		{"too many files", func(t *testing.T) ([]byte, string) {
			files := make([]modifyTestFile, maxModifyUploadFiles+1)
			for i := range files {
				files[i] = validFile
			}
			return modifyTestMultipart(t, base, files, true)
		}, "At most"},
		{"empty message", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, map[string]any{"message": "  ", "attachment_revision": 0, "attachments": []any{}}, nil, true)
		}, "message is required"},
		{"bad file name", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "..", contentType: "text/plain", data: []byte("x")}}, true)
		}, "invalid name"},
		{"unsupported type", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "doc.pdf", contentType: "application/pdf", data: []byte("%PDF")}}, true)
		}, "not a supported"},
		{"unsupported gif", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "a.gif", contentType: "image/gif", data: []byte("GIF89a")}}, true)
		}, "not a supported"},
		{"excel type only aliases csv extension", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "note.txt", contentType: "application/vnd.ms-excel", data: []byte("text")}}, true)
		}, "not a supported"},
		{"binary spreadsheet renamed csv", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "sheet.csv", contentType: "application/vnd.ms-excel",
				data: []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}}}, true)
		}, "UTF-8"},
		{"empty file", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "empty.txt", contentType: "text/plain"}}, true)
		}, "empty"},
		{"invalid utf8", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "secret-name.txt", contentType: "text/plain",
				data: []byte{0xff, 0xfe}}}, true)
		}, "UTF-8"},
		{"nul text", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "nul.txt", contentType: "text/plain",
				data: []byte("a\x00b")}}, true)
		}, "UTF-8"},
		{"image mismatch", func(t *testing.T) ([]byte, string) {
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "fake.png", contentType: "image/png", data: []byte("text")}}, true)
		}, "does not match"},
		{"malformed image", func(t *testing.T) ([]byte, string) {
			bad := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 20)...)
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "bad.png", contentType: "image/png", data: bad}}, true)
		}, "not a valid image"},
		{"oversized file part", func(t *testing.T) ([]byte, string) {
			big := bytes.Repeat([]byte("x"), maxAgentImageBytes+1)
			return modifyTestMultipart(t, base, []modifyTestFile{{name: "big.txt", contentType: "text/plain", data: big}}, true)
		}, "byte limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := tc.body(t)
			_, err := parseModifyUploadHTTP(t, body, contentType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestParseModifyUploadValidatesMarksAndCombinedBudget(t *testing.T) {
	validPNG := modifyTestPNG(t, 1, 1)

	t.Run("marks and a text file pass together", func(t *testing.T) {
		request := map[string]any{
			"message": "marks and text", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
			"images":      modifyTestMarkImages(t, maxAgentImages),
		}
		body, contentType := modifyTestMultipart(t, request, []modifyTestFile{
			{name: "notes.txt", contentType: "text/plain", data: []byte("note")},
		}, true)
		upload, err := parseModifyUploadHTTP(t, body, contentType)
		require.NoError(t, err)
		assert.Len(t, upload.MarkImages, maxAgentImages)
		assert.Greater(t, upload.MarkImageBytes, int64(0))
	})

	t.Run("marks count against uploaded image limit", func(t *testing.T) {
		request := map[string]any{
			"message": "too many images", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
			"images":      modifyTestMarkImages(t, maxAgentImages),
		}
		body, contentType := modifyTestMultipart(t, request, []modifyTestFile{
			{name: "shot.png", contentType: "image/png", data: validPNG},
		}, true)
		_, err := parseModifyUploadHTTP(t, body, contentType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at most")
	})

	t.Run("invalid mark is refused by existing validation", func(t *testing.T) {
		request := map[string]any{
			"message": "bad mark", "attachment_revision": 0, "attachments": []any{},
			"images": []map[string]string{{"data": "not-base64", "mime_type": "image/png"}},
		}
		body, contentType := modifyTestMultipart(t, request, nil, true)
		_, err := parseModifyUploadHTTP(t, body, contentType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "base64")
	})

	t.Run("combined text limit", func(t *testing.T) {
		request := map[string]any{
			"message": "text", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}, map[string]any{"file": 1}},
		}
		half := maxModifyUploadTextBytes/2 + 1
		body, contentType := modifyTestMultipart(t, request, []modifyTestFile{
			{name: "a.txt", contentType: "text/plain", data: bytes.Repeat([]byte("a"), half)},
			{name: "b.txt", contentType: "text/plain", data: bytes.Repeat([]byte("b"), half)},
		}, true)
		_, err := parseModifyUploadHTTP(t, body, contentType)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "combined")
	})

	t.Run("budget helper covers combined marks and reused files", func(t *testing.T) {
		files := func(n int, mimeType string, size int64) []modifyBudgetFile {
			out := make([]modifyBudgetFile, n)
			for i := range out {
				out[i] = modifyBudgetFile{MIMEType: mimeType, Bytes: size}
			}
			return out
		}
		require.NoError(t, checkModifyUploadBudget(messages.EnglishUS, 1, 1<<20,
			[]modifyBudgetFile{{MIMEType: "image/jpeg", Bytes: 15 << 20}}))
		err := checkModifyUploadBudget(messages.EnglishUS, 1, 1<<20,
			[]modifyBudgetFile{{MIMEType: "image/jpeg", Bytes: 15<<20 + 1}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "combined")

		err = checkModifyUploadBudget(messages.EnglishUS, 0, 0,
			files(maxModifyUploadFiles+1, "text/plain", 1))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "At most")

		err = checkModifyUploadBudget(messages.EnglishUS, 0, 0,
			[]modifyBudgetFile{{MIMEType: "text/csv", Bytes: maxModifyUploadTextBytes + 1}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "combined")

		err = checkModifyUploadBudget(messages.EnglishUS, 0, 0,
			[]modifyBudgetFile{{MIMEType: "application/pdf", Bytes: 1}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid")
	})

	t.Run("new image budget uses original bytes", func(t *testing.T) {
		upload := &modifyUpload{Files: []modifyUploadFile{{
			MIMEType: "image/png", Size: 10, RawImageBytes: 100,
		}}}
		require.Equal(t, []modifyBudgetFile{{MIMEType: "image/png", Bytes: 100}}, upload.NewBudgetFiles())
	})
}

func TestParseModifyUploadFingerprintCoversCanonicalInput(t *testing.T) {
	pngData := modifyTestPNG(t, 1, 1)
	files := []modifyTestFile{{name: "shot.png", contentType: "image/png", data: pngData}}
	request := map[string]any{
		"message": "same", "attachment_revision": 3,
		"attachments": []any{map[string]any{"file": 0}},
	}
	parse := func(t *testing.T, req any, fileList []modifyTestFile) [32]byte {
		t.Helper()
		body, contentType := modifyTestMultipart(t, req, fileList, true)
		upload, err := parseModifyUploadHTTP(t, body, contentType)
		require.NoError(t, err)
		return upload.Fingerprint
	}

	first := parse(t, request, files)
	second := parse(t, request, files)
	assert.Equal(t, first, second, "a different multipart boundary does not change the fingerprint")

	changedRequest := map[string]any{
		"message": "different", "attachment_revision": 3,
		"attachments": []any{map[string]any{"file": 0}},
	}
	assert.NotEqual(t, first, parse(t, changedRequest, files))

	changedRevision := map[string]any{
		"message": "same", "attachment_revision": 4,
		"attachments": []any{map[string]any{"file": 0}},
	}
	assert.NotEqual(t, first, parse(t, changedRevision, files))

	changedRef := map[string]any{
		"message": "same", "attachment_revision": 3,
		"attachments": []any{map[string]any{"id": "saved"}},
	}
	assert.NotEqual(t, first, parse(t, changedRef, nil))

	changedName := []modifyTestFile{{name: "other.png", contentType: "image/png", data: pngData}}
	assert.NotEqual(t, first, parse(t, request, changedName))

	textFiles := []modifyTestFile{{name: "note.txt", contentType: "text/plain", data: []byte("one")}}
	textRequest := map[string]any{
		"message": "same", "attachment_revision": 3,
		"attachments": []any{map[string]any{"file": 0}},
	}
	textFirst := parse(t, textRequest, textFiles)
	assert.NotEqual(t, textFirst, parse(t, textRequest, []modifyTestFile{
		{name: "note.txt", contentType: "text/markdown", data: []byte("one")},
	}))
	assert.NotEqual(t, textFirst, parse(t, textRequest, []modifyTestFile{
		{name: "note.txt", contentType: "text/plain", data: []byte("two")},
	}))
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestParseModifyUploadBodyLimitAndErrorMapping(t *testing.T) {
	request := map[string]any{
		"message": "hi", "attachment_revision": 0, "attachments": []any{},
	}
	body, contentType := modifyTestMultipart(t, request, nil, true)

	t.Run("router body overrun maps to 413 keeping its limit", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		limit := int64(len(body) - 1)
		req.Body = http.MaxBytesReader(nil, req.Body, limit)
		_, err := parseModifyUpload(req, messages.EnglishUS)
		require.Error(t, err)
		var uploadErr *modifyUploadError
		require.ErrorAs(t, err, &uploadErr)
		assert.Equal(t, http.StatusRequestEntityTooLarge, uploadErr.Status)
		assert.Equal(t, limit, uploadErr.LimitBytes)
	})

	t.Run("own multipart ceiling maps to 413", func(t *testing.T) {
		stream := io.MultiReader(bytes.NewReader(body), io.LimitReader(zeroReader{}, maxModifyUploadBodyBytes+1))
		req := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", stream)
		req.Header.Set("Content-Type", contentType)
		_, err := parseModifyUpload(req, messages.EnglishUS)
		require.Error(t, err)
		var uploadErr *modifyUploadError
		require.ErrorAs(t, err, &uploadErr)
		assert.Equal(t, http.StatusRequestEntityTooLarge, uploadErr.Status)
		assert.Equal(t, int64(maxModifyUploadBodyBytes), uploadErr.LimitBytes)
	})

	t.Run("write mapping keeps localization and never leaks names", func(t *testing.T) {
		w := httptest.NewRecorder()
		httpReq := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", nil)
		writeModifyUploadError(w, httpReq, modifyUploadTooLarge(messages.EnglishUS, 1024))
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Contains(t, w.Body.String(), "1024")

		w = httptest.NewRecorder()
		writeModifyUploadError(w, httpReq, modifyUploadBadRequest(messages.Text(messages.EnglishUS, "server.api.modifyUpload.invalidRequest")))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.JSONEq(t, `{"error":"The file upload request is invalid.","code":"invalid_attachment"}`, w.Body.String())

		secretBody, secretType := modifyTestMultipart(t, map[string]any{
			"message": "hi", "attachment_revision": 0,
			"attachments": []any{map[string]any{"file": 0}},
		}, []modifyTestFile{{name: "secret-name.txt", contentType: "text/plain", data: []byte{0xff}}}, true)
		_, err := parseModifyUploadHTTP(t, secretBody, secretType)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret-name")
	})
}
