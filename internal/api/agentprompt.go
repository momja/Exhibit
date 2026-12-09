package api

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
)

const (
	maxAgentMessageBytes    = 256 << 10
	maxAgentImages          = 8
	maxAgentImageBytes      = 5 << 20
	maxAgentTotalImageBytes = 16 << 20
)

// Validate before Prompt touches selection files, credentials, or subprocess
// stdin. The service-wide body ceiling remains a separate transport bound.
func (req agentPromptRequest) validate() ([]agent.ImageContent, error) {
	if len(req.Message) > maxAgentMessageBytes {
		return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.messageExceedsByteLimit", "limit", maxAgentMessageBytes))
	}
	if strings.TrimSpace(req.Message) == "" {
		return nil, fmt.Errorf("%s", messages.Text(messages.EnglishUS, "server.api.agentprompt.messageRequired"))
	}
	if !agent.ValidTimeZone(req.TimeZone) {
		return nil, fmt.Errorf("time_zone must be an IANA time zone name")
	}
	return promptImages(req.Images)
}

// Prompt and question replies share attachment validation before either path
// writes a selection file or delivers user input to the waiting sidecar.
func promptImages(input []agentPromptImage) ([]agent.ImageContent, error) {
	if len(input) > maxAgentImages {
		return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages))
	}
	images := make([]agent.ImageContent, 0, len(input))
	total := 0
	for i, im := range input {
		mime := im.MimeType
		if mime == "" {
			mime = "image/png"
		}
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageHasUnsupportedMIMEType", "index", i+1))
		}
		if len(im.Data) == 0 {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageEmpty", "index", i+1))
		}
		if len(im.Data) > base64.StdEncoding.EncodedLen(maxAgentImageBytes) {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageExceedsByteDecodedLimit", "index", i+1, "limit", maxAgentImageBytes))
		}
		data, err := base64.StdEncoding.Strict().DecodeString(im.Data)
		if err != nil {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageValidBase64", "index", i+1))
		}
		if len(data) > maxAgentImageBytes {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageExceedsByteDecodedLimit", "index", i+1, "limit", maxAgentImageBytes))
		}
		total += len(data)
		if total > maxAgentTotalImageBytes {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imagesExceedByteTotalDecodedLimit", "limit", maxAgentTotalImageBytes))
		}
		if http.DetectContentType(data) != mime {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.api.agentprompt.imageDoesMatchDeclaredMIMEType", "index", i+1))
		}
		images = append(images, agent.ImageContent{Type: "image", Data: im.Data, MimeType: mime})
	}
	return images, nil
}
