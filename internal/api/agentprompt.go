package api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
)

const (
	maxAgentMessageBytes    = 256 << 10
	maxAgentImages          = 8
	maxAgentImageBytes      = 5 << 20
	maxAgentTotalImageBytes = 16 << 20
)

// Validate before Prompt touches selection files, credentials, or subprocess
// stdin. The service-wide body ceiling remains a separate transport bound.
func (req agentPromptRequest) validate(loc messages.Locale) ([]agent.ImageContent, error) {
	if len(req.Message) > maxAgentMessageBytes {
		return nil, errors.New(messages.Text(loc, "server.api.agentprompt.messageExceedsByteLimit", "limit", messages.Number(loc, maxAgentMessageBytes)))
	}
	if strings.TrimSpace(req.Message) == "" {
		return nil, errors.New(messages.Text(loc, "server.api.agentprompt.messageRequired"))
	}
	if !agent.ValidTimeZone(req.TimeZone) {
		return nil, errors.New(messages.Text(loc, "server.api.agentprompt.invalidTimeZone"))
	}
	return promptImages(loc, req.Images)
}

// Prompt and question replies share attachment validation before either path
// writes a selection file or delivers user input to the waiting sidecar.
func promptImages(loc messages.Locale, input []agentPromptImage) ([]agent.ImageContent, error) {
	if len(input) > maxAgentImages {
		return nil, errors.New(messages.Text(loc, "server.api.agentprompt.mostImagesMayAttached", "count", maxAgentImages))
	}
	images := make([]agent.ImageContent, 0, len(input))
	total := 0
	for i, im := range input {
		index := messages.Number(loc, int64(i+1)) // the image's position, for errors
		mime := im.MimeType
		if mime == "" {
			mime = "image/png"
		}
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageHasUnsupportedMIMEType", "index", index))
		}
		if len(im.Data) == 0 {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageEmpty", "index", index))
		}
		if len(im.Data) > base64.StdEncoding.EncodedLen(maxAgentImageBytes) {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageExceedsByteDecodedLimit", "index", index, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		data, err := base64.StdEncoding.Strict().DecodeString(im.Data)
		if err != nil {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageValidBase64", "index", index))
		}
		if len(data) > maxAgentImageBytes {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageExceedsByteDecodedLimit", "index", index, "limit", messages.Number(loc, maxAgentImageBytes)))
		}
		total += len(data)
		if total > maxAgentTotalImageBytes {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imagesExceedByteTotalDecodedLimit", "limit", messages.Number(loc, maxAgentTotalImageBytes)))
		}
		if http.DetectContentType(data) != mime {
			return nil, errors.New(messages.Text(loc, "server.api.agentprompt.imageDoesNotMatchDeclaredMIMEType", "index", index))
		}
		images = append(images, agent.ImageContent{Type: "image", Data: im.Data, MimeType: mime})
	}
	return images, nil
}
