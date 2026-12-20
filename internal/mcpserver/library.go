package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type artifactSummary struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Tags      []string `json:"tags"`
	UpdatedAt string   `json:"updated_at"`
	CreatedAt string   `json:"created_at"`
}

func (t *tools) searchArtifacts(ctx context.Context, _ *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	query := url.Values{"q": {in.Query}, "limit": {strconv.Itoa(limit)}}
	if len(in.Tags) > 0 {
		query.Set("tags", strings.Join(in.Tags, ","))
	}
	var artifacts []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Tags  []struct {
			Name string `json:"name"`
		} `json:"tags"`
		UpdatedAt string `json:"updated_at"`
		CreatedAt string `json:"created_at"`
	}
	if err := t.call(ctx, http.MethodGet, "/api/artifacts?"+query.Encode(), nil, &artifacts); err != nil {
		return nil, nil, err
	}
	summaries := make([]artifactSummary, 0, len(artifacts))
	for _, a := range artifacts {
		tags := make([]string, 0, len(a.Tags))
		for _, tag := range a.Tags {
			tags = append(tags, tag.Name)
		}
		summaries = append(summaries, artifactSummary{ID: a.ID, Title: a.Title, Tags: tags, UpdatedAt: a.UpdatedAt, CreatedAt: a.CreatedAt})
	}
	return jsonText(summaries)
}

func (t *tools) createArtifact(ctx context.Context, _ *mcp.CallToolRequest, in createInput) (*mcp.CallToolResult, any, error) {
	created, err := t.writeSource(ctx, http.MethodPost, "/api/artifacts", in)
	if err != nil {
		return nil, nil, err
	}
	if _, err := artifactPath(created.Artifact.ID, ""); err != nil {
		return nil, nil, errors.New("Exhibit returned no valid artifact id. Use search_artifacts and get_artifact before creating another artifact")
	}
	defer t.lockArtifact(created.Artifact.ID)()
	r := t.revisions(created.Artifact.ID)
	r.sourceRevision = created.Artifact.SourceRevision
	r.themeMarker = created.marked()
	t.remember(created.Artifact.ID, r)
	note := "Created the artifact."
	if len(created.NetworkFootprint) != 0 {
		note += " Network origins found in the document must be approved by the owner in Exhibit before the artifact can reach them."
	}
	return jsonText(struct {
		ID               string   `json:"id"`
		NetworkFootprint []string `json:"network_footprint"`
		sourceReceipt
	}{
		ID:               created.Artifact.ID,
		NetworkFootprint: created.NetworkFootprint,
		sourceReceipt:    t.receipt(created.Artifact.ID, created.sourceMetadata, note, in.Setup, true),
	})
}

func jsonText(value any) (*mcp.CallToolResult, any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, nil, err
	}
	return text(string(data)), nil, nil
}
