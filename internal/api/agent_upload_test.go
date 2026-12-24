package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/messages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type agentUploadTestFile struct {
	name        string
	contentType string
	data        []byte
}

func agentUploadTestPNG(t *testing.T, w, h int) []byte {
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

func buildAgentUploadMultipart(t *testing.T, request any, files []agentUploadTestFile, includeRequest bool) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if includeRequest {
		var raw []byte
		switch v := request.(type) {
		case []byte:
			raw = v
		case string:
			raw = []byte(v)
		default:
			var err error
			raw, err = json.Marshal(v)
			require.NoError(t, err)
		}
		part, err := writer.CreateFormField("request")
		require.NoError(t, err)
		_, err = part.Write(raw)
		require.NoError(t, err)
	}
	for _, file := range files {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", `form-data; name="files"; filename="`+file.name+`"`)
		if file.contentType != "" {
			header.Set("Content-Type", file.contentType)
		}
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write(file.data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return body.Bytes(), writer.FormDataContentType()
}

func parseAgentUploadHTTP(t *testing.T, body []byte, contentType string) (*agentPromptUpload, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	return parseAgentPromptUpload(req, messages.EnglishUS)
}

func TestParseAgentPromptUploadMultipartAndExistingJSON(t *testing.T) {
	pngData := agentUploadTestPNG(t, 2, 2)
	request := map[string]any{
		"message":             "Use these files",
		"submission_id":       "draft-123",
		"attachment_revision": 4,
		"attachment_ids":      []string{"old-one"},
		"snippets":            []string{`<button id="go">Go</button>`},
	}
	body, contentType := buildAgentUploadMultipart(t, request, []agentUploadTestFile{
		{name: "shot.png", contentType: "image/png", data: pngData},
		{name: "notes.txt", contentType: "", data: []byte("hello\n")},
		{name: "readme.md", contentType: "application/octet-stream", data: []byte("# Title")},
		{name: "rows.csv", contentType: "text/csv", data: []byte("a,b\n1,2\n")},
		{name: "config.json", contentType: "application/json", data: []byte(`{"a":1}`)},
	}, true)
	upload, err := parseAgentUploadHTTP(t, body, contentType)
	require.NoError(t, err)
	require.True(t, upload.Multipart)
	assert.Equal(t, "draft-123", upload.SubmissionID)
	assert.Equal(t, int64(4), upload.AttachmentRevision)
	assert.True(t, upload.Selection.Specified)
	assert.Equal(t, []string{"old-one"}, upload.Selection.IDs)
	assert.Equal(t, "Use these files", upload.Request.Message)
	assert.Equal(t, []string{`<button id="go">Go</button>`}, upload.Request.Snippets)
	require.Len(t, upload.Files, 5)
	assert.Equal(t, "image/png", upload.Files[0].MIMEType)
	assert.True(t, upload.Files[0].IsImage)
	assert.Equal(t, int64(len(pngData)), upload.Files[0].Size)
	assert.Equal(t, "text/plain", upload.Files[1].MIMEType)
	assert.Equal(t, "text/markdown", upload.Files[2].MIMEType)
	assert.Equal(t, "text/csv", upload.Files[3].MIMEType)
	assert.Equal(t, "application/json", upload.Files[4].MIMEType)

	// Existing JSON callers remain valid and expose no new fields.
	legacy, err := parseAgentUploadHTTP(t, []byte(`{"message":"plain request"}`), "application/json")
	require.NoError(t, err)
	assert.False(t, legacy.Multipart)
	assert.Empty(t, legacy.SubmissionID)
	assert.Zero(t, legacy.AttachmentRevision)
	assert.False(t, legacy.Selection.Specified)
	assert.Empty(t, legacy.Files)
	assert.Equal(t, "plain request", legacy.Request.Message)

	// Omitted attachment_ids inherits; [] clears.
	clearBody, clearType := buildAgentUploadMultipart(t, map[string]any{
		"message": "clear", "submission_id": "s2", "attachment_revision": 0, "attachment_ids": []string{},
	}, nil, true)
	cleared, err := parseAgentUploadHTTP(t, clearBody, clearType)
	require.NoError(t, err)
	assert.True(t, cleared.Selection.Specified)
	assert.Empty(t, cleared.Selection.IDs)
	inheritBody, inheritType := buildAgentUploadMultipart(t, map[string]any{
		"message": "inherit", "submission_id": "s3", "attachment_revision": 0,
	}, nil, true)
	inherited, err := parseAgentUploadHTTP(t, inheritBody, inheritType)
	require.NoError(t, err)
	assert.False(t, inherited.Selection.Specified)
}

func TestParseAgentPromptUploadRequiresSubmissionAndRevisionForAttachmentContract(t *testing.T) {
	validFiles := []agentUploadTestFile{{name: "ok.png", contentType: "image/png", data: agentUploadTestPNG(t, 1, 1)}}

	body, contentType := buildAgentUploadMultipart(t, map[string]any{
		"message": "missing revision", "submission_id": "multipart-1",
	}, validFiles, true)
	_, err := parseAgentUploadHTTP(t, body, contentType)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "attachment_revision")

	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"json missing submission", `{"message":"hi","attachment_revision":0,"attachment_ids":[]}`, "submission_id"},
		{"json missing revision", `{"message":"hi","submission_id":"json-1","attachment_ids":[]}`, "attachment_revision"},
		{"json inherit missing submission", `{"message":"hi","attachment_revision":0}`, "submission_id"},
		{"json invalid submission", `{"message":"hi","submission_id":"bad id","attachment_revision":0,"attachment_ids":[]}`, "submission_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseAgentUploadHTTP(t, []byte(tc.raw), "application/json")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	for _, tc := range []struct {
		name string
		raw  string
		ids  []string
	}{
		{"json explicit clear", `{"message":"hi","submission_id":"json-clear","attachment_revision":0,"attachment_ids":[]}`, []string{}},
		{"json inherit", `{"message":"hi","submission_id":"json-inherit","attachment_revision":0}`, nil},
		{"json explicit reuse", `{"message":"hi","submission_id":"json-reuse","attachment_revision":0,"attachment_ids":["saved-1"]}`, []string{"saved-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upload, err := parseAgentUploadHTTP(t, []byte(tc.raw), "application/json")
			require.NoError(t, err)
			assert.False(t, upload.Multipart)
			assert.True(t, upload.AttachmentRevisionSet)
			assert.Equal(t, int64(0), upload.AttachmentRevision)
			assert.Equal(t, tc.ids, upload.Selection.IDs)
			if tc.ids == nil {
				assert.False(t, upload.Selection.Specified)
			} else {
				assert.True(t, upload.Selection.Specified)
			}
			assert.True(t, upload.usesAttachmentContract())
		})
	}

	legacy, err := parseAgentUploadHTTP(t, []byte(`{"message":"plain"}`), "application/json")
	require.NoError(t, err)
	assert.False(t, legacy.usesAttachmentContract())
	legacyWithID, err := parseAgentUploadHTTP(t, []byte(`{"message":"plain","submission_id":"legacy-1"}`), "application/json")
	require.NoError(t, err)
	assert.Equal(t, "legacy-1", legacyWithID.SubmissionID)
	assert.False(t, legacyWithID.usesAttachmentContract())
}

func agentUploadTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{R: uint8(40 + x*60), G: uint8(80 + y*60), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}))
	return buf.Bytes()
}

func TestParseAgentPromptUploadDocumentTypeAliases(t *testing.T) {
	request := map[string]any{"message": "aliases", "submission_id": "aliases-1", "attachment_revision": 0}
	body, contentType := buildAgentUploadMultipart(t, request, []agentUploadTestFile{
		{name: "rows.csv", contentType: "application/vnd.ms-excel", data: []byte("a,b\n1,2\n")},
		{name: "ROWS.CSV", contentType: "application/vnd.ms-excel; charset=UTF-8", data: []byte("c,d\n3,4\n")},
		{name: "note.md", contentType: "text/x-markdown", data: []byte("# Title")},
		{name: "photo.jpg", contentType: "image/jpg", data: agentUploadTestJPEG(t)},
	}, true)
	upload, err := parseAgentUploadHTTP(t, body, contentType)
	require.NoError(t, err)
	require.Len(t, upload.Files, 4)
	assert.Equal(t, "text/csv", upload.Files[0].MIMEType)
	assert.Equal(t, "text/csv", upload.Files[1].MIMEType)
	assert.Equal(t, "text/markdown", upload.Files[2].MIMEType)
	assert.Equal(t, "image/jpeg", upload.Files[3].MIMEType)
	assert.True(t, upload.Files[3].IsImage)

	for _, tc := range []struct {
		name        string
		filename    string
		contentType string
		data        []byte
		want        string
	}{
		{"xls stays unsupported", "sheet.xls", "application/vnd.ms-excel", []byte("not csv data"), "not a supported"},
		{"xlsx stays unsupported", "sheet.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", []byte("PK\x03\x04"), "not a supported"},
		{"excel type only aliases csv extension", "note.txt", "application/vnd.ms-excel", []byte("text"), "not a supported"},
		{"binary spreadsheet renamed csv", "sheet.csv", "application/vnd.ms-excel", []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, "UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := buildAgentUploadMultipart(t, request, []agentUploadTestFile{{
				name: tc.filename, contentType: tc.contentType, data: tc.data,
			}}, true)
			_, err := parseAgentUploadHTTP(t, body, contentType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestParseAgentPromptUploadRefusesUnboundedAndInvalidInput(t *testing.T) {
	pngData := agentUploadTestPNG(t, 1, 1)
	validFile := agentUploadTestFile{name: "ok.png", contentType: "image/png", data: pngData}
	base := map[string]any{"message": "hi", "submission_id": "sub", "attachment_revision": 0}

	for _, tc := range []struct {
		name          string
		request       any
		files         []agentUploadTestFile
		includeReq    bool
		wantErrorPart string
	}{
		{"missing submission", map[string]any{"message": "hi", "attachment_revision": 0}, nil, true, "submission_id"},
		{"invalid submission", map[string]any{"message": "hi", "submission_id": "has space", "attachment_revision": 0}, nil, true, "submission_id"},
		{"negative revision", map[string]any{"message": "hi", "submission_id": "sub", "attachment_revision": -1}, nil, true, "attachment_revision"},
		{"fractional revision", `{"message":"hi","submission_id":"sub","attachment_revision":1.5}`, nil, true, "attachment_revision"},
		{"selection null", `{"message":"hi","submission_id":"sub","attachment_revision":0,"attachment_ids":null}`, nil, true, "attachment_ids"},
		{"selection object", `{"message":"hi","submission_id":"sub","attachment_revision":0,"attachment_ids":{"a":1}}`, nil, true, "attachment_ids"},
		{"duplicate selection", map[string]any{"message": "hi", "submission_id": "sub", "attachment_revision": 0, "attachment_ids": []string{"a", "a"}}, nil, true, "more than once"},
		{"missing request part", nil, []agentUploadTestFile{validFile}, false, "invalid"},
		{"invalid json", []byte(`{"message":`), nil, true, "invalid"},
		{"empty message", map[string]any{"message": "  ", "submission_id": "sub", "attachment_revision": 0}, nil, true, "message is required"},
		{"unsupported type", base, []agentUploadTestFile{{name: "doc.pdf", contentType: "application/pdf", data: []byte("%PDF")}}, true, "not a supported"},
		{"unsupported gif", base, []agentUploadTestFile{{name: "a.gif", contentType: "image/gif", data: []byte("GIF89a")}}, true, "not a supported"},
		{"bad name", base, []agentUploadTestFile{{name: "..", contentType: "text/plain", data: []byte("x")}}, true, "invalid name"},
		{"empty file", base, []agentUploadTestFile{{name: "empty.txt", contentType: "text/plain", data: nil}}, true, "empty"},
		{"invalid utf8", base, []agentUploadTestFile{{name: "bad.txt", contentType: "text/plain", data: []byte{0xff, 0xfe}}}, true, "UTF-8"},
		{"nul text", base, []agentUploadTestFile{{name: "nul.txt", contentType: "text/plain", data: []byte("a\x00b")}}, true, "UTF-8"},
		{"image mismatch", base, []agentUploadTestFile{{name: "fake.png", contentType: "image/png", data: []byte("text")}}, true, "does not match"},
		{"malformed image", base, []agentUploadTestFile{{name: "bad.png", contentType: "image/png", data: append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 20)...)}}, true, "not a valid image"},
		{"image too large", base, []agentUploadTestFile{{name: "big.png", contentType: "image/png", data: bytes.Repeat([]byte{1}, maxAgentImageBytes+1)}}, true, "byte limit"},
		{"too many files", base, []agentUploadTestFile{
			validFile, validFile, validFile, validFile, validFile, validFile, validFile, validFile, validFile,
		}, true, "At most"},
		{"text combined too large", base, []agentUploadTestFile{
			{name: "a.txt", contentType: "text/plain", data: bytes.Repeat([]byte("a"), maxAgentAttachmentTextBytes/2+1)},
			{name: "b.txt", contentType: "text/plain", data: bytes.Repeat([]byte("b"), maxAgentAttachmentTextBytes/2+1)},
		}, true, "combined"},
		{"mark images count against limit", map[string]any{
			"message": "hi", "submission_id": "sub", "attachment_revision": 0,
			"images": makeMarkImages(t, maxAgentImages),
		}, []agentUploadTestFile{validFile}, true, "at most"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := buildAgentUploadMultipart(t, tc.request, tc.files, tc.includeReq)
			_, err := parseAgentUploadHTTP(t, body, contentType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrorPart)
		})
	}

	t.Run("body over hard multipart limit", func(t *testing.T) {
		body, contentType := buildAgentUploadMultipart(t, bytes.Repeat([]byte("x"), maxAgentAttachmentMultipartBytes+1), nil, true)
		_, err := parseAgentUploadHTTP(t, body, contentType)
		require.Error(t, err)
		var uploadErr *agentUploadError
		require.ErrorAs(t, err, &uploadErr)
		assert.Equal(t, http.StatusRequestEntityTooLarge, uploadErr.Status)
	})
}

func makeMarkImages(t *testing.T, n int) []map[string]string {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString(agentUploadTestPNG(t, 1, 1))
	images := make([]map[string]string, 0, n)
	for i := 0; i < n; i++ {
		images = append(images, map[string]string{"data": encoded, "mime_type": "image/png"})
	}
	return images
}

func TestParseAgentPromptUploadAcceptsMarkImagesSeparatelyFromFileCount(t *testing.T) {
	pngData := agentUploadTestPNG(t, 1, 1)
	encoded := base64.StdEncoding.EncodeToString(pngData)
	request := map[string]any{
		"message": "marked", "submission_id": "sub", "attachment_revision": 0,
		"images": []map[string]string{{"data": encoded, "mime_type": "image/png"}},
	}
	body, contentType := buildAgentUploadMultipart(t, request, []agentUploadTestFile{
		{name: "a.txt", contentType: "text/plain", data: []byte("ok")},
	}, true)
	upload, err := parseAgentUploadHTTP(t, body, contentType)
	require.NoError(t, err)
	require.Len(t, upload.MarkImages, 1)
	assert.Greater(t, upload.MarkImageBytes, int64(0))
	require.Len(t, upload.Files, 1)
	assert.False(t, upload.Files[0].IsImage)
}

func TestWriteAgentUploadErrorMapsQuotaAndBodyLimits(t *testing.T) {
	r := newTestRouter(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/agent/sessions/s/prompt", nil)
	r.writeAgentUploadError(w, req, &storageQuotaError{LimitBytes: 10, UsageBytes: 9, WriteBytes: 2, AdditionalBytes: 2})
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Contains(t, w.Body.String(), "storage_quota_exceeded")

	w = httptest.NewRecorder()
	r.writeAgentUploadError(w, req, &agentUploadError{Status: http.StatusRequestEntityTooLarge, LimitBytes: 1024, Message: "long"})
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Contains(t, w.Body.String(), "1024")

	w = httptest.NewRecorder()
	r.writeAgentUploadError(w, req, agentUploadBadRequest(messages.Text(messages.EnglishUS, "server.api.agentUpload.invalidRequest")))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.JSONEq(t, `{"error":"The attachment upload request is invalid.","code":"invalid_attachment"}`, w.Body.String())

	w = httptest.NewRecorder()
	r.writeAgentUploadError(w, req, storeErrForTest())
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "no longer available")
}

func storeErrForTest() error {
	return errAttachmentNotFoundForTest
}

var errAttachmentNotFoundForTest = &agentUploadError{
	Status: http.StatusNotFound, Code: "attachment_not_found",
	Message: messages.Text(messages.EnglishUS, "server.api.agentUpload.attachmentNotFound"),
}

func TestAgentUploadErrorMessagesNeverIncludeUploadedNameOrContent(t *testing.T) {
	body, contentType := buildAgentUploadMultipart(t, map[string]any{
		"message": "hi", "submission_id": "sub", "attachment_revision": 0,
	}, []agentUploadTestFile{{name: "secret-name.txt", contentType: "text/plain", data: []byte{0xff}}}, true)
	_, err := parseAgentUploadHTTP(t, body, contentType)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-name")
	assert.NotContains(t, err.Error(), "file content")
	assert.False(t, strings.Contains(err.Error(), "secret"))
}
