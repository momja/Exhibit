// Package mcpapi describes the setup data shared by Jigsmith and the MCP
// server. These fields can reach a model. Keep account records, sign-in
// links, fingerprints and the owner's private decisions out of this package.
package mcpapi

type Manifest struct {
	Connections []ConnectionRequest `json:"connections,omitempty" jsonschema:"Up to eight providers from list_connections, one request per provider. The owner chooses the account in Jigsmith."`
	AI          *RequestDetails     `json:"ai,omitempty" jsonschema:"This MCP service advertises no AI methods. Omit this for new tools. Preserve a still-needed declaration on edits."`
}

type ConnectionRequest struct {
	Provider string `json:"provider" jsonschema:"Exact provider id from list_connections"`
	RequestDetails
}

type RequestDetails struct {
	Reason   string `json:"reason" jsonschema:"Short plain-text explanation of the feature and data it uses, at most 1000 characters. No credentials, account details or links."`
	Optional bool   `json:"optional,omitempty" jsonschema:"True if this enhances an optional feature. The owner can skip any request."`
}

// These are the only fields of the owner's review that leave Jigsmith. Keep
// display text, sign-in destinations, payment and decision history private.
type AccessItem struct {
	Kind     string `json:"kind"`
	Provider string `json:"provider,omitempty"`
	Origin   string `json:"origin,omitempty"`
	Status   string `json:"status"`
}

type SetupStatus struct {
	NeedsReview bool         `json:"needs_review"`
	Items       []AccessItem `json:"items"`
}

// Even owner-scoped MCP credentials get a projection, never an account record,
// a private endpoint or an identifier they could use to select an account.
type Service struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Origins        []string `json:"origins"`
	Saved          bool     `json:"saved"`
	NeedsReconnect bool     `json:"needs_reconnect"`
}

type Link struct {
	Provider       string   `json:"provider"`
	Origins        []string `json:"origins"`
	Status         string   `json:"status"`
	Linked         bool     `json:"linked"`
	MissingOrigins []string `json:"missing_origins"`
	RelayAllowed   bool     `json:"relay_allowed"`
}

type Directory struct {
	Enabled         *bool        `json:"enabled"`
	Providers       []Service    `json:"providers"`
	Connections     []Link       `json:"connections"`
	PendingRequests []string     `json:"pending_requests"`
	SetupStatus     *SetupStatus `json:"setup_status,omitempty"`
}
