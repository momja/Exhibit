package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/inference"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/store"
)

// Private conversation attachment uploads (Exh-b81t).
//
// A Modify draft sends its request JSON and any new files in one bounded
// multipart body. The helpers here parse and validate that body before any
// bytes or rows are written, then stage validated files under the owner's
// quota and resolve explicit reuse or inherited active files. No route is
// registered here: the integration layer wires these helpers into the prompt
// and History routes and supplies its live in-use check to removal.
//
// Request shape:
//
//	POST ...?idle_only=1&stream_id=...
//	Content-Type: multipart/form-data; boundary=...
//	  request = JSON of the usual prompt body plus
//	            submission_id, attachment_revision, attachment_ids
//	  files   = repeated binary file parts (optional)
//
// attachment_ids omitted inherits the caller-supplied active IDs (or the last
// saved turn when none are supplied), [] clears, and an array uses those saved
// IDs in order. Newly uploaded files always follow those IDs. attachment_ids
// are opaque saved upload IDs scoped to one owner's artifact and conversation;
// filenames, message text and turn IDs never identify an upload.

const (
	maxAgentAttachmentFiles          = 8
	maxAgentAttachmentTextBytes      = 64 << 10
	maxAgentAttachmentMultipartBytes = 24 << 20
	maxAgentAttachmentNameBytes      = 255
	maxAgentAttachmentIDBytes        = 255
	maxAgentAttachmentSubmissionMax  = 256
	agentAttachmentStagingTTL        = 15 * time.Minute

	// agentSubmissionIDHeader mirrors the multipart request body submission_id
	// so Stop can cancel an upload before the server finishes reading its body.
	agentSubmissionIDHeader = "X-Exhibit-Submission-ID"
)

var errAgentUploadBodyTooLarge = errors.New("attachment upload body exceeds its limit")

// agentAttachmentSelection is the parsed attachment_ids field. Specified is
// false only when the field was omitted, which is the inherit case; [] sets
// Specified true with an empty list, which clears inherited files.
type agentAttachmentSelection struct {
	IDs       []string
	Specified bool
}

// agentUploadFile is one validated new file before it is staged. Data is the
// validated representation that will be stored (metadata removed for images,
// the exact UTF-8 bytes for documents).
type agentUploadFile struct {
	Name          string
	MIMEType      string
	Size          int64
	Data          []byte
	IsImage       bool
	RawImageBytes int64
	Width         int
	Height        int
}

// agentPromptUpload is the parsed request plus its validated new files. The
// integration layer keeps SubmissionID and AttachmentRevision for idempotency
// and the runtime revision check, and passes MarkImages to the session as it
// already does for the JSON prompt route.
type agentPromptUpload struct {
	Request               agentPromptRequest
	MarkImages            []agent.ImageContent
	MarkImageBytes        int64
	SubmissionID          string
	AttachmentRevision    int64
	AttachmentRevisionSet bool
	Selection             agentAttachmentSelection
	Files                 []agentUploadFile
	Multipart             bool
}

// usesAttachmentContract reports whether this prompt uses the private
// conversation attachment protocol rather than the legacy JSON prompt shape.
func (u *agentPromptUpload) usesAttachmentContract() bool {
	return u != nil && (u.Multipart || len(u.Files) > 0 || u.Selection.Specified || u.AttachmentRevisionSet)
}

// agentUploadError is a client-facing upload or attachment error. Status is
// the HTTP refusal; Code is an optional machine-readable marker.
type agentUploadError struct {
	Status     int
	Code       string
	Message    string
	LimitBytes int64
	Err        error
}

func (e *agentUploadError) Error() string { return e.Message }
func (e *agentUploadError) Unwrap() error { return e.Err }

func newAgentUploadError(status int, code, message string, err error) *agentUploadError {
	return &agentUploadError{Status: status, Code: code, Message: message, Err: err}
}

func agentUploadBadRequest(message string) *agentUploadError {
	return newAgentUploadError(http.StatusBadRequest, "invalid_attachment", message, nil)
}

// agentUploadReadFailure maps a body/part read failure to the upload error
// shape, preserving the router's 413 for a global MaxBytesReader overrun and
// this parser's own 24 MiB multipart ceiling.
func agentUploadReadFailure(loc messages.Locale, err error, limited *agentUploadLimitedReader) *agentUploadError {
	limit := int64(maxAgentAttachmentMultipartBytes)
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) && maxErr.Limit > 0 {
		limit = maxErr.Limit
	} else if limited == nil || (!limited.exceeded && !errors.Is(err, errAgentUploadBodyTooLarge)) {
		return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	return &agentUploadError{
		Status: http.StatusRequestEntityTooLarge, Code: "upload_too_large",
		Message:    messages.Text(loc, "server.api.agentUpload.invalidRequest"),
		LimitBytes: limit,
	}
}

// writeAgentUploadError maps our typed attachment errors, storage quota and
// store attachment errors to API responses. It never logs names or content.
func (ro *Router) writeAgentUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var quota *storageQuotaError
	if errors.As(err, &quota) {
		quota.respond(w, r)
		return
	}
	var upload *agentUploadError
	if errors.As(err, &upload) {
		if upload.Status == http.StatusRequestEntityTooLarge && upload.LimitBytes > 0 {
			writeBodyTooLarge(w, r, upload.LimitBytes)
			return
		}
		if upload.Code != "" {
			writeJSON(w, upload.Status, map[string]string{"error": upload.Message, "code": upload.Code})
			return
		}
		writeError(w, upload.Status, upload.Message)
		return
	}
	switch {
	case errors.Is(err, store.ErrAttachmentInUse):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": messages.Text(requestLocale(r), "server.api.agentUpload.attachmentInUse"),
			"code":  "attachment_in_use",
		})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": messages.Text(requestLocale(r), "server.api.agentUpload.attachmentNotFound"),
			"code":  "attachment_not_found",
		})
	case errors.Is(err, store.ErrInvalidAttachment):
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.agentUpload.invalidRequest"))
	default:
		serverError(w, r, "handle conversation attachment", err)
	}
}

type agentUploadRawFile struct {
	name        string
	contentType string
	data        []byte
}

type agentUploadWire struct {
	agentPromptRequest
	SubmissionID       string          `json:"submission_id"`
	AttachmentRevision json.RawMessage `json:"attachment_revision"`
	AttachmentIDs      json.RawMessage `json:"attachment_ids"`
}

// parseAgentPromptUpload reads either the multipart upload contract or the
// existing JSON prompt body. It validates the prompt fields, marks and new
// files, including the shared file/image/text bounds, before anything is
// written. The body is bounded by both the router's request limit and this
// parser's own multipart ceiling.
func parseAgentPromptUpload(r *http.Request, loc messages.Locale) (*agentPromptUpload, error) {
	contentType := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if strings.EqualFold(mediaType, "multipart/form-data") {
		return parseAgentMultipartUpload(r, params["boundary"], loc)
	}
	limited := &agentUploadLimitedReader{r: requestBodyReader(r), remaining: maxAgentAttachmentMultipartBytes}
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, agentUploadReadFailure(loc, err, limited)
	}
	return decodeAgentPromptUpload(body, loc, false)
}

// validateAgentPromptSubmissionHeader checks the optional submission header
// against the parsed request body. A legacy multipart caller that supplies no
// header still works because the body carries submission_id; if the header is
// present it must name the same submission.
func validateAgentPromptSubmissionHeader(r *http.Request, upload *agentPromptUpload, loc messages.Locale) error {
	values := r.Header.Values(agentSubmissionIDHeader)
	if len(values) == 0 {
		return nil
	}
	if len(values) != 1 || upload == nil || values[0] == "" || values[0] != upload.SubmissionID {
		return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
			messages.Text(loc, "server.api.agentUpload.invalidRequest"), nil)
	}
	return nil
}

func parseAgentMultipartUpload(r *http.Request, boundary string, loc messages.Locale) (*agentPromptUpload, error) {
	if boundary == "" {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	limited := &agentUploadLimitedReader{r: requestBodyReader(r), remaining: maxAgentAttachmentMultipartBytes}
	reader := multipart.NewReader(limited, boundary)
	var requestBody []byte
	var rawFiles []agentUploadRawFile
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, agentUploadReadFailure(loc, err, limited)
		}
		name := part.FormName()
		switch name {
		case "request":
			if requestBody != nil {
				_ = part.Close()
				return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
			}
			data, err := io.ReadAll(io.LimitReader(part, maxAgentAttachmentMultipartBytes+1))
			_ = part.Close()
			if err != nil {
				return nil, agentUploadReadFailure(loc, err, limited)
			}
			if int64(len(data)) > maxAgentAttachmentMultipartBytes {
				return nil, &agentUploadError{
					Status: http.StatusRequestEntityTooLarge, Code: "upload_too_large",
					Message:    messages.Text(loc, "server.api.agentUpload.invalidRequest"),
					LimitBytes: maxAgentAttachmentMultipartBytes,
				}
			}
			requestBody = data
		case "files":
			if len(rawFiles) >= maxAgentAttachmentFiles {
				_ = part.Close()
				return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.tooManyFiles", "count", messages.Number(loc, maxAgentAttachmentFiles)))
			}
			data, err := io.ReadAll(io.LimitReader(part, maxAgentImageBytes+1))
			filename := part.FileName()
			partType := part.Header.Get("Content-Type")
			_ = part.Close()
			if err != nil {
				return nil, agentUploadReadFailure(loc, err, limited)
			}
			index := messages.Number(loc, int64(len(rawFiles)+1))
			if int64(len(data)) > maxAgentImageBytes {
				return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.fileTooLarge", "index", index, "limit", messages.Number(loc, maxAgentImageBytes)))
			}
			if filename == "" {
				return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidFilename", "index", index))
			}
			rawFiles = append(rawFiles, agentUploadRawFile{name: filename, contentType: partType, data: data})
		default:
			_ = part.Close()
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
		}
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return nil, agentUploadReadFailure(loc, err, limited)
	}
	if requestBody == nil {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	upload, err := decodeAgentPromptUpload(requestBody, loc, true)
	if err != nil {
		return nil, err
	}
	upload.Multipart = true
	files := make([]agentUploadFile, 0, len(rawFiles))
	for i, raw := range rawFiles {
		file, err := validateAgentUploadFile(loc, i+1, raw.name, raw.contentType, raw.data)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	upload.Files = files
	if err := checkAgentUploadBudgets(loc, upload.MarkImages, upload.MarkImageBytes, files); err != nil {
		return nil, err
	}
	return upload, nil
}

func decodeAgentPromptUpload(body []byte, loc messages.Locale, multipartUpload bool) (*agentPromptUpload, error) {
	var wire agentUploadWire
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&wire); err != nil {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	if err := ensureNoTrailingJSON(decoder); err != nil {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	submissionID := wire.SubmissionID
	revision, revisionSet, err := parseAgentAttachmentRevision(wire.AttachmentRevision)
	if err != nil {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.revisionInvalid"))
	}
	selection, err := parseAgentAttachmentSelection(wire.AttachmentIDs)
	if err != nil {
		if errors.Is(err, errAgentDuplicateAttachmentID) {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.duplicateAttachmentID"))
		}
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.selectionInvalid"))
	}
	usesContract := multipartUpload || revisionSet || selection.Specified
	if usesContract {
		if submissionID == "" {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.submissionRequired"))
		}
		if err := validateAgentUploadSubmissionID(submissionID); err != nil {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.submissionInvalid"))
		}
		if !revisionSet {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.revisionInvalid"))
		}
	} else if submissionID != "" {
		if err := validateAgentUploadSubmissionID(submissionID); err != nil {
			return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.submissionInvalid"))
		}
	}
	images, err := wire.agentPromptRequest.validate(loc)
	if err != nil {
		return nil, newAgentUploadError(http.StatusBadRequest, "invalid_attachment", err.Error(), err)
	}
	markBytes, err := agentImageContentBytes(images)
	if err != nil {
		return nil, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
	}
	return &agentPromptUpload{
		Request:               wire.agentPromptRequest,
		MarkImages:            images,
		MarkImageBytes:        markBytes,
		SubmissionID:          submissionID,
		AttachmentRevision:    revision,
		AttachmentRevisionSet: revisionSet,
		Selection:             selection,
		Files:                 []agentUploadFile{},
	}, nil
}

func ensureNoTrailingJSON(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errors.New("trailing JSON")
	}
	return err
}

func validateAgentUploadSubmissionID(id string) error {
	if id == "" || len(id) > maxAgentAttachmentSubmissionMax || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return errors.New("invalid submission id")
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid submission id")
		}
	}
	return nil
}

func parseAgentAttachmentRevision(raw json.RawMessage) (int64, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false, nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return 0, false, errors.New("null revision")
	}
	var revision int64
	if err := json.Unmarshal(trimmed, &revision); err != nil || revision < 0 {
		return 0, false, errors.New("invalid revision")
	}
	return revision, true, nil
}

var errAgentDuplicateAttachmentID = errors.New("duplicate attachment id")

func parseAgentAttachmentSelection(raw json.RawMessage) (agentAttachmentSelection, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return agentAttachmentSelection{}, nil
	}
	if bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' || len(trimmed) > 4096 {
		return agentAttachmentSelection{}, errors.New("attachment_ids must be an array")
	}
	var ids []string
	if err := json.Unmarshal(trimmed, &ids); err != nil {
		return agentAttachmentSelection{}, err
	}
	if ids == nil {
		ids = []string{}
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if err := validateAgentAttachmentID(id); err != nil {
			return agentAttachmentSelection{}, err
		}
		if seen[id] {
			return agentAttachmentSelection{}, errAgentDuplicateAttachmentID
		}
		seen[id] = true
	}
	return agentAttachmentSelection{IDs: ids, Specified: true}, nil
}

func validateAgentAttachmentID(id string) error {
	if id == "" || len(id) > maxAgentAttachmentIDBytes || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return errors.New("invalid attachment id")
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid attachment id")
		}
	}
	return nil
}

func validateAgentUploadFilename(name string) error {
	if name == "" || len(name) > maxAgentAttachmentNameBytes || !utf8.ValidString(name) || strings.TrimSpace(name) == "" || name == "." || name == ".." {
		return errors.New("invalid file name")
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || unicode.IsControl(r) {
			return errors.New("invalid file name")
		}
	}
	return nil
}

func agentAttachmentMIMEForName(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".txt"):
		return "text/plain"
	case strings.HasSuffix(lower, ".md"), strings.HasSuffix(lower, ".markdown"):
		return "text/markdown"
	case strings.HasSuffix(lower, ".csv"):
		return "text/csv"
	case strings.HasSuffix(lower, ".json"):
		return "application/json"
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	}
	return ""
}

func isAgentAttachmentImageMIME(mimeType string) bool {
	return mimeType == "image/png" || mimeType == "image/jpeg" || mimeType == "image/webp"
}

func isAgentAttachmentTextMIME(mimeType string) bool {
	switch mimeType {
	case "text/plain", "text/markdown", "text/csv", "application/json":
		return true
	}
	return false
}

func validateAgentUploadFile(loc messages.Locale, index int, name, contentType string, raw []byte) (agentUploadFile, error) {
	if err := validateAgentUploadFilename(name); err != nil {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidFilename", "index", messages.Number(loc, int64(index))))
	}
	declared := ""
	if strings.TrimSpace(contentType) != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.invalidRequest"))
		}
		declared = strings.ToLower(strings.TrimSpace(mediaType))
	}
	if declared == "" || declared == "application/octet-stream" {
		declared = agentAttachmentMIMEForName(name)
	}
	switch declared {
	case "image/jpg":
		declared = "image/jpeg"
	case "text/x-markdown":
		declared = "text/markdown"
	case "application/vnd.ms-excel":
		// Browsers on Windows often report CSV files with Excel's legacy
		// MIME type. Only normalize it for .csv names; byte validation below
		// still rejects binary spreadsheet contents.
		if strings.HasSuffix(strings.ToLower(name), ".csv") {
			declared = "text/csv"
		}
	}
	if declared == "" {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.unsupportedFileType", "index", messages.Number(loc, int64(index))))
	}
	if len(raw) == 0 {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.fileEmpty", "index", messages.Number(loc, int64(index))))
	}
	indexArg := messages.Number(loc, int64(index))
	if isAgentAttachmentImageMIME(declared) {
		if int64(len(raw)) > maxAgentImageBytes {
			return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.fileTooLarge", "index", indexArg, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		if http.DetectContentType(raw) != declared {
			return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageMismatch", "index", indexArg))
		}
		prepared, err := inference.PrepareAttachmentImage(declared, raw)
		if err != nil {
			switch {
			case errors.Is(err, inference.ErrImageAnimated):
				return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageAnimated", "index", indexArg))
			case errors.Is(err, inference.ErrImageDimensions):
				return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageDimensions", "index", indexArg))
			case errors.Is(err, inference.ErrImageOrientation):
				return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageOrientation", "index", indexArg))
			case errors.Is(err, inference.ErrImageMismatch):
				return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageMismatch", "index", indexArg))
			default:
				return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.imageMalformed", "index", indexArg))
			}
		}
		if int64(len(prepared.Data)) > maxAgentImageBytes {
			return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.fileTooLarge", "index", indexArg, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		return agentUploadFile{
			Name: name, MIMEType: declared, Size: int64(len(prepared.Data)), Data: prepared.Data,
			IsImage: true, RawImageBytes: int64(len(raw)), Width: prepared.Width, Height: prepared.Height,
		}, nil
	}
	if !isAgentAttachmentTextMIME(declared) {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.unsupportedFileType", "index", indexArg))
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.textInvalid", "index", indexArg))
	}
	if int64(len(raw)) > maxAgentAttachmentTextBytes {
		return agentUploadFile{}, agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.textTooLarge", "limit", messages.Number(loc, maxAgentAttachmentTextBytes)))
	}
	return agentUploadFile{
		Name: name, MIMEType: declared, Size: int64(len(raw)), Data: raw, IsImage: false,
	}, nil
}

func checkAgentUploadBudgets(loc messages.Locale, markImages []agent.ImageContent, markBytes int64, files []agentUploadFile) error {
	if len(files) > maxAgentAttachmentFiles {
		return agentUploadBadRequest(messages.Text(loc, "server.api.agentUpload.tooManyFiles", "count", messages.Number(loc, maxAgentAttachmentFiles)))
	}
	imageCount := len(markImages)
	imageBytes := markBytes
	textBytes := int64(0)
	for _, file := range files {
		if file.IsImage {
			imageCount++
			imageBytes += file.RawImageBytes
		} else {
			textBytes += file.Size
		}
	}
	if imageCount > maxAgentImages {
		return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
			messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages), nil)
	}
	if imageBytes > maxAgentTotalImageBytes {
		return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
			messages.Text(loc, "server.api.agentUpload.imagesTooLarge", "limit", messages.Number(loc, maxAgentTotalImageBytes)), nil)
	}
	if textBytes > maxAgentAttachmentTextBytes {
		return newAgentUploadError(http.StatusBadRequest, "invalid_attachment",
			messages.Text(loc, "server.api.agentUpload.textTooLarge", "limit", messages.Number(loc, maxAgentAttachmentTextBytes)), nil)
	}
	return nil
}

func agentImageContentBytes(images []agent.ImageContent) (int64, error) {
	var total int64
	for _, image := range images {
		raw, err := base64.StdEncoding.Strict().DecodeString(image.Data)
		if err != nil {
			return 0, err
		}
		total += int64(len(raw))
	}
	return total, nil
}

// agentUploadLimitedReader caps a multipart/JSON body without buffering it.
// It allows exactly remaining bytes and reports a distinct error on the first
// extra byte.
type agentUploadLimitedReader struct {
	r         io.Reader
	remaining int64
	exceeded  bool
}

func (l *agentUploadLimitedReader) Read(p []byte) (int, error) {
	if l.exceeded {
		return 0, errAgentUploadBodyTooLarge
	}
	if l.remaining <= 0 {
		var one [1]byte
		n, err := l.r.Read(one[:])
		if n > 0 {
			l.exceeded = true
			return 0, errAgentUploadBodyTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}
