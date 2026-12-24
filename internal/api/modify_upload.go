package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/inference"
	"github.com/momja/Jigsmith/internal/messages"
)

// Bounded parsing and validation of a file-aware Modify prompt (Exh-b81t).
// No bytes or rows are staged here and no route is wired yet. A multipart
// request contains exactly one request JSON part and zero or more files parts;
// the request's ordered attachments list maps saved IDs or file part indices.
const (
	maxModifyUploadFiles     = 8
	maxModifyUploadTextBytes = 64 << 10
	maxModifyUploadBodyBytes = 24 << 20
	maxModifyUploadNameBytes = 255
	maxModifyUploadIDBytes   = 255
)

var errModifyUploadBodyTooLarge = errors.New("modify upload body exceeds its limit")

type modifyUploadFile struct {
	Name          string
	MIMEType      string
	Data          []byte
	Size          int64
	RawImageBytes int64
	Width         int
	Height        int
}

// modifyAttachmentReference is one ordered attachment selection entry. A
// reference names either a saved attachment ID or one files part by index.
type modifyAttachmentReference struct {
	ID        string `json:"id,omitempty"`
	IsFile    bool   `json:"is_file,omitempty"`
	FileIndex int    `json:"file_index,omitempty"`
}

type modifyUpload struct {
	Request        agentPromptRequest
	Revision       uint64
	References     []modifyAttachmentReference
	Files          []modifyUploadFile
	Fingerprint    [32]byte
	MarkImages     []agent.ImageContent
	MarkImageBytes int64
}

type modifyUploadRawFile struct {
	name        string
	contentType string
	data        []byte
}

type modifyUploadError struct {
	Status         int
	Code           string
	Message        string
	LimitBytes     int64
	Fingerprint    [32]byte
	HasFingerprint bool
}

func (e *modifyUploadError) Error() string { return e.Message }

func modifyUploadBadRequest(message string) *modifyUploadError {
	return &modifyUploadError{
		Status:  http.StatusBadRequest,
		Code:    "invalid_attachment",
		Message: message,
	}
}

func modifyUploadTooLarge(loc messages.Locale, limit int64) *modifyUploadError {
	return &modifyUploadError{
		Status:     http.StatusRequestEntityTooLarge,
		Code:       "upload_too_large",
		Message:    messages.Text(loc, "server.api.bodylimit.tooLarge", "size", messages.Bytes(loc, limit)),
		LimitBytes: limit,
	}
}

type modifyUploadWire struct {
	agentPromptRequest
	AttachmentRevision json.RawMessage `json:"attachment_revision"`
	Attachments        json.RawMessage `json:"attachments"`
}

func withModifyUploadFingerprint(err error, fingerprint [32]byte) error {
	var uploadErr *modifyUploadError
	if errors.As(err, &uploadErr) {
		uploadErr.Fingerprint = fingerprint
		uploadErr.HasFingerprint = true
	}
	return err
}

// parseModifyUpload reads one bounded multipart Modify request. It validates
// the prompt fields, marks, new files, references and combined initial budget
// without writing anything. The route supplies the submission ID header and
// checks the saved-file selection revision and reuse budget after resolution.
func parseModifyUpload(r *http.Request, loc messages.Locale) (*modifyUpload, error) {
	var requestBody []byte
	var rawFiles []modifyUploadRawFile
	rawFail := func(err error) (*modifyUpload, error) {
		return nil, withModifyUploadFingerprint(err, modifyUploadRawFingerprint(requestBody, rawFiles))
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest")))
	}
	limited := &modifyUploadLimitedReader{r: modifyUploadBody(r), remaining: maxModifyUploadBodyBytes}
	reader := multipart.NewReader(limited, params["boundary"])
	requestSeen := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return rawFail(modifyUploadReadError(loc, err, limited))
		}
		switch part.FormName() {
		case "request":
			if requestSeen {
				_ = part.Close()
				return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest")))
			}
			requestSeen = true
			data, err := io.ReadAll(io.LimitReader(part, maxModifyUploadBodyBytes+1))
			_ = part.Close()
			if err != nil {
				return rawFail(modifyUploadReadError(loc, err, limited))
			}
			if int64(len(data)) > maxModifyUploadBodyBytes {
				return rawFail(modifyUploadTooLarge(loc, maxModifyUploadBodyBytes))
			}
			requestBody = data
		case "files":
			if len(rawFiles) >= maxModifyUploadFiles {
				_ = part.Close()
				return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.tooManyFiles", "count", messages.Number(loc, maxModifyUploadFiles))))
			}
			data, err := io.ReadAll(io.LimitReader(part, maxAgentImageBytes+1))
			filename := part.FileName()
			contentType := part.Header.Get("Content-Type")
			_ = part.Close()
			if err != nil {
				return rawFail(modifyUploadReadError(loc, err, limited))
			}
			index := len(rawFiles) + 1
			if int64(len(data)) > maxAgentImageBytes {
				return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.fileTooLarge",
					"index", messages.Number(loc, int64(index)), "limit", messages.Number(loc, maxAgentImageBytes))))
			}
			rawFiles = append(rawFiles, modifyUploadRawFile{name: filename, contentType: contentType, data: data})
		default:
			_ = part.Close()
			return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest")))
		}
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return rawFail(modifyUploadReadError(loc, err, limited))
	}
	if !requestSeen {
		return rawFail(modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest")))
	}
	upload, err := parseModifyUploadRequest(requestBody, loc)
	if err != nil {
		return rawFail(err)
	}
	upload.Fingerprint = modifyUploadFingerprint(upload.Request, upload.Revision, upload.References, rawFiles)
	fail := func(err error) (*modifyUpload, error) {
		return nil, withModifyUploadFingerprint(err, upload.Fingerprint)
	}
	if err := validateModifyUploadReferences(loc, upload.References, len(rawFiles)); err != nil {
		return fail(err)
	}
	files := make([]modifyUploadFile, 0, len(rawFiles))
	for i, raw := range rawFiles {
		file, err := validateModifyUploadFile(loc, i+1, raw)
		if err != nil {
			return fail(err)
		}
		files = append(files, file)
	}
	upload.Files = files
	if err := checkModifyUploadBudget(loc, len(upload.MarkImages), upload.MarkImageBytes, upload.NewBudgetFiles()); err != nil {
		return fail(err)
	}
	return upload, nil
}

func parseModifyUploadRequest(body []byte, loc messages.Locale) (*modifyUpload, error) {
	var wire modifyUploadWire
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&wire); err != nil || modifyUploadHasTrailingJSON(decoder) {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
	}
	revision, err := parseModifyUploadRevision(wire.AttachmentRevision)
	if err != nil {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.revisionInvalid"))
	}
	references, err := parseModifyUploadAttachments(wire.Attachments, loc)
	if err != nil {
		return nil, err
	}
	images, err := wire.agentPromptRequest.validate(loc)
	if err != nil {
		return nil, &modifyUploadError{Status: http.StatusBadRequest, Code: "invalid_attachment", Message: err.Error()}
	}
	markBytes, err := modifyMarkImageBytes(images)
	if err != nil {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
	}
	return &modifyUpload{
		Request:        wire.agentPromptRequest,
		Revision:       revision,
		References:     references,
		MarkImages:     images,
		MarkImageBytes: markBytes,
	}, nil
}

func modifyUploadHasTrailingJSON(decoder *json.Decoder) bool {
	var extra any
	err := decoder.Decode(&extra)
	return err != io.EOF
}

func parseModifyUploadRevision(raw json.RawMessage) (uint64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, errors.New("missing revision")
	}
	var revision uint64
	if err := json.Unmarshal(trimmed, &revision); err != nil {
		return 0, err
	}
	return revision, nil
}

func parseModifyUploadAttachments(raw json.RawMessage, loc messages.Locale) ([]modifyAttachmentReference, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '[' {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
	}
	if len(items) > maxModifyUploadFiles {
		return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.tooManyFiles", "count", messages.Number(loc, maxModifyUploadFiles)))
	}
	references := make([]modifyAttachmentReference, 0, len(items))
	for _, item := range items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil || len(fields) != 1 {
			return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
		}
		if rawID, ok := fields["id"]; ok {
			var id *string
			if err := json.Unmarshal(rawID, &id); err != nil || id == nil || validateModifyUploadID(*id) != nil {
				return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
			}
			references = append(references, modifyAttachmentReference{ID: *id})
			continue
		}
		rawFile, ok := fields["file"]
		if !ok {
			return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
		}
		var index *uint64
		if err := json.Unmarshal(rawFile, &index); err != nil || index == nil || *index >= maxModifyUploadFiles {
			return nil, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
		}
		references = append(references, modifyAttachmentReference{IsFile: true, FileIndex: int(*index)})
	}
	return references, nil
}

func validateModifyUploadID(id string) error {
	if id == "" || len(id) > maxModifyUploadIDBytes || !utf8.ValidString(id) || strings.TrimSpace(id) != id {
		return errors.New("invalid attachment id")
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid attachment id")
		}
	}
	return nil
}

func validateModifyUploadReferences(loc messages.Locale, references []modifyAttachmentReference, fileCount int) error {
	if len(references) > maxModifyUploadFiles {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.tooManyFiles", "count", messages.Number(loc, maxModifyUploadFiles)))
	}
	usedFiles := make([]bool, fileCount)
	seenIDs := make(map[string]bool, len(references))
	for _, reference := range references {
		if reference.IsFile {
			if reference.FileIndex < 0 || reference.FileIndex >= fileCount {
				return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.attachmentsInvalid"))
			}
			if usedFiles[reference.FileIndex] {
				return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.duplicateFileReference"))
			}
			usedFiles[reference.FileIndex] = true
			continue
		}
		if seenIDs[reference.ID] {
			return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.duplicateAttachmentID"))
		}
		seenIDs[reference.ID] = true
	}
	for i, used := range usedFiles {
		if !used {
			return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.unusedFile", "index", messages.Number(loc, int64(i+1))))
		}
	}
	return nil
}

func modifyUploadMIMEForName(name string) string {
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

func isModifyImageMIME(mimeType string) bool {
	return mimeType == "image/png" || mimeType == "image/jpeg" || mimeType == "image/webp"
}

func isModifyTextMIME(mimeType string) bool {
	switch mimeType {
	case "text/plain", "text/markdown", "text/csv", "application/json":
		return true
	}
	return false
}

func validateModifyUploadFilename(name string) error {
	if name == "" || len(name) > maxModifyUploadNameBytes || !utf8.ValidString(name) ||
		strings.TrimSpace(name) == "" || name == "." || name == ".." {
		return errors.New("invalid file name")
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || unicode.IsControl(r) {
			return errors.New("invalid file name")
		}
	}
	return nil
}

func validateModifyUploadFile(loc messages.Locale, index int, raw modifyUploadRawFile) (modifyUploadFile, error) {
	indexArg := messages.Number(loc, int64(index))
	if err := validateModifyUploadFilename(raw.name); err != nil {
		return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidFilename", "index", indexArg))
	}
	declared := ""
	if strings.TrimSpace(raw.contentType) != "" {
		mediaType, _, err := mime.ParseMediaType(raw.contentType)
		if err != nil {
			return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
		}
		declared = strings.ToLower(strings.TrimSpace(mediaType))
	}
	if declared == "" || declared == "application/octet-stream" {
		declared = modifyUploadMIMEForName(raw.name)
	}
	switch declared {
	case "image/jpg":
		declared = "image/jpeg"
	case "text/x-markdown":
		declared = "text/markdown"
	case "application/vnd.ms-excel":
		if strings.HasSuffix(strings.ToLower(raw.name), ".csv") {
			declared = "text/csv"
		}
	}
	if isModifyImageMIME(declared) {
		if len(raw.data) == 0 {
			return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.fileEmpty", "index", indexArg))
		}
		if int64(len(raw.data)) > maxAgentImageBytes {
			return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.fileTooLarge",
				"index", indexArg, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		if http.DetectContentType(raw.data) != declared {
			return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageMismatch", "index", indexArg))
		}
		prepared, err := inference.PrepareAttachmentImage(declared, raw.data)
		if err != nil {
			return modifyUploadFile{}, modifyUploadImageError(loc, indexArg, err)
		}
		if int64(len(prepared.Data)) > maxAgentImageBytes {
			return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.fileTooLarge",
				"index", indexArg, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		return modifyUploadFile{
			Name: raw.name, MIMEType: declared, Data: prepared.Data,
			Size: int64(len(prepared.Data)), RawImageBytes: int64(len(raw.data)),
			Width: prepared.Width, Height: prepared.Height,
		}, nil
	}
	if !isModifyTextMIME(declared) {
		return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.unsupportedFileType", "index", indexArg))
	}
	if len(raw.data) == 0 {
		return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.fileEmpty", "index", indexArg))
	}
	if !utf8.Valid(raw.data) || bytes.IndexByte(raw.data, 0) >= 0 {
		return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.textInvalid", "index", indexArg))
	}
	if int64(len(raw.data)) > maxModifyUploadTextBytes {
		return modifyUploadFile{}, modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.textTooLarge",
			"limit", messages.Number(loc, maxModifyUploadTextBytes)))
	}
	return modifyUploadFile{
		Name: raw.name, MIMEType: declared, Data: raw.data, Size: int64(len(raw.data)),
	}, nil
}

func modifyUploadImageError(loc messages.Locale, indexArg string, err error) *modifyUploadError {
	switch {
	case errors.Is(err, inference.ErrImageAnimated):
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageAnimated", "index", indexArg))
	case errors.Is(err, inference.ErrImageDimensions):
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageDimensions", "index", indexArg))
	case errors.Is(err, inference.ErrImageOrientation):
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageOrientation", "index", indexArg))
	case errors.Is(err, inference.ErrImageMismatch):
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageMismatch", "index", indexArg))
	default:
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imageMalformed", "index", indexArg))
	}
}

func modifyMarkImageBytes(images []agent.ImageContent) (int64, error) {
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

// modifyBudgetFile is one attachment's contribution to the combined limits.
// Bytes is the stored size for reused files and text, or the original byte
// count for a freshly uploaded image so a file's metadata cannot hide size.
type modifyBudgetFile struct {
	MIMEType string
	Bytes    int64
}

func (f modifyUploadFile) BudgetFile() modifyBudgetFile {
	size := f.Size
	if isModifyImageMIME(f.MIMEType) && f.RawImageBytes > 0 {
		size = f.RawImageBytes
	}
	return modifyBudgetFile{MIMEType: f.MIMEType, Bytes: size}
}

func (u *modifyUpload) NewBudgetFiles() []modifyBudgetFile {
	files := make([]modifyBudgetFile, 0, len(u.Files))
	for _, file := range u.Files {
		files = append(files, file.BudgetFile())
	}
	return files
}

// checkModifyUploadBudget enforces the attachment count, combined mark and
// uploaded/reused image count and bytes, and combined text bytes. Call once
// with the new files during parsing and again after saved references resolve,
// with every selected attachment and the same marks and mark byte count.
func checkModifyUploadBudget(loc messages.Locale, markImageCount int, markImageBytes int64, attachments []modifyBudgetFile) error {
	if len(attachments) > maxModifyUploadFiles {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.tooManyFiles", "count", messages.Number(loc, maxModifyUploadFiles)))
	}
	imageCount := markImageCount
	imageBytes := markImageBytes
	textBytes := int64(0)
	for _, attachment := range attachments {
		switch {
		case isModifyImageMIME(attachment.MIMEType):
			imageCount++
			imageBytes += attachment.Bytes
		case isModifyTextMIME(attachment.MIMEType):
			textBytes += attachment.Bytes
		default:
			return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
		}
	}
	if imageCount > maxAgentImages {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages))
	}
	if imageBytes > maxAgentTotalImageBytes {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.imagesTooLarge",
			"limit", messages.Number(loc, maxAgentTotalImageBytes)))
	}
	if textBytes > maxModifyUploadTextBytes {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.textTooLarge",
			"limit", messages.Number(loc, maxModifyUploadTextBytes)))
	}
	return nil
}

type modifyUploadFingerprintFile struct {
	Name        string
	ContentType string
	Size        int64
}

func modifyUploadFingerprint(req agentPromptRequest, revision uint64, references []modifyAttachmentReference, files []modifyUploadRawFile) [32]byte {
	hash := sha256.New()
	_, _ = io.WriteString(hash, "jigsmith-modify-upload-v1\x00")
	header := struct {
		Request    agentPromptRequest
		Revision   uint64
		References []modifyAttachmentReference
		Files      []modifyUploadFingerprintFile
	}{Request: req, Revision: revision, References: references}
	for _, file := range files {
		header.Files = append(header.Files, modifyUploadFingerprintFile{
			Name: file.name, ContentType: file.contentType, Size: int64(len(file.data)),
		})
	}
	_ = json.NewEncoder(hash).Encode(header)
	for _, file := range files {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(file.data)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write(file.data)
	}
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}

func modifyUploadRawFingerprint(requestBody []byte, files []modifyUploadRawFile) [32]byte {
	hash := sha256.New()
	_, _ = io.WriteString(hash, "jigsmith-modify-upload-raw-v1\x00")
	writeBytes := func(data []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(data)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write(data)
	}
	writeBytes(requestBody)
	for _, file := range files {
		writeBytes([]byte(file.name))
		writeBytes([]byte(file.contentType))
		writeBytes(file.data)
	}
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}

func modifyUploadReadError(loc messages.Locale, err error, limited *modifyUploadLimitedReader) *modifyUploadError {
	limit := int64(maxModifyUploadBodyBytes)
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) && maxErr.Limit > 0 {
		limit = maxErr.Limit
	} else if limited == nil || (!limited.exceeded && !errors.Is(err, errModifyUploadBodyTooLarge)) {
		return modifyUploadBadRequest(messages.Text(loc, "server.api.modifyUpload.invalidRequest"))
	}
	return modifyUploadTooLarge(loc, limit)
}

func writeModifyUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var uploadErr *modifyUploadError
	if errors.As(err, &uploadErr) {
		if uploadErr.Status == http.StatusRequestEntityTooLarge && uploadErr.LimitBytes > 0 {
			writeBodyTooLarge(w, r, uploadErr.LimitBytes)
			return
		}
		status := uploadErr.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		if uploadErr.Code != "" {
			writeJSON(w, status, map[string]string{"error": uploadErr.Message, "code": uploadErr.Code})
			return
		}
		writeError(w, status, uploadErr.Message)
		return
	}
	serverError(w, r, "handle modify upload", err)
}

// modifyUploadLimitedReader applies the route's own ceiling on top of the
// router-wide MaxBytesReader without buffering the multipart body.
type modifyUploadLimitedReader struct {
	r         io.Reader
	remaining int64
	exceeded  bool
}

func (l *modifyUploadLimitedReader) Read(p []byte) (int, error) {
	if l.exceeded {
		return 0, errModifyUploadBodyTooLarge
	}
	if l.remaining <= 0 {
		var one [1]byte
		n, err := l.r.Read(one[:])
		if n > 0 {
			l.exceeded = true
			return 0, errModifyUploadBodyTooLarge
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
