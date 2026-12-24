package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// Sentinel errors returned by Store implementations; handlers map them to
// HTTP status codes.
var (
	// ErrNotFound means the row (or an owner-scoped row it references) does not exist.
	ErrNotFound = errors.New("not found")
	// ErrDuplicateName means a name uniqueness constraint was violated —
	// per-owner for tags and collections, instance-wide for a local login
	// name (av-rzvf), which has only one namespace because there is only one
	// user directory.
	ErrDuplicateName = errors.New("name already exists")
	// ErrLastAdmin means a change was refused because it would have left the
	// instance with no enabled admin — nobody able to create an account,
	// re-enable one, or reset a password (av-utap). It is a refusal, not a
	// failure: nothing was written.
	ErrLastAdmin = errors.New("the last enabled admin cannot be demoted or disabled")
	// ErrNotUpdatable means an update map named a column callers may not
	// write (updatableArtifactColumns). The key came out of a decoded request
	// body, so it is a bad request rather than a server fault, and handlers
	// map it to 400 — a 500 would report the caller's typo as our outage.
	ErrNotUpdatable = errors.New("not an updatable column")
	// ErrDuplicateShare means the artifact already carries the share being
	// minted: a grant to that same account, or — since av-lrae made the
	// anonymous link singular — a second link. Both are refused by a unique
	// index rather than by a handler, and this is that refusal typed, so the
	// API answers 409 instead of reporting a schema invariant doing its job as
	// a server fault. Being specific costs nothing here: the caller has
	// already been proved to own the artifact.
	ErrDuplicateShare = errors.New("a share for that artifact and recipient already exists")
	// ErrInvalidRecipient means a grant was requested without a positive recipient id.
	ErrInvalidRecipient = errors.New("recipient_id must be positive")
	// ErrAmbiguousUser means a handle matched more than one account, which
	// only email can do — external_id is UNIQUE. It is an error rather than a
	// "first match wins" because the caller is about to give somebody access
	// to somebody else's artifact, and the wrong somebody is the failure the
	// whole grant model exists to avoid.
	ErrAmbiguousUser = errors.New("that address names more than one account")
)

type Tier int

const (
	Tier1 Tier = 1
	Tier2 Tier = 2
)

type Artifact struct {
	VersionSeq     int       `json:"version_seq"`
	ID             string    `json:"id"`
	OwnerID        int64     `json:"owner_id"`
	Title          string    `json:"title"`
	SourceBlobID   string    `json:"source_blob_id"`
	SourceRevision string    `json:"source_revision"`
	WidgetRevision string    `json:"widget_revision"`
	SourceURL      string    `json:"source_url"`
	Tier           Tier      `json:"tier"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// NetworkAllowlist is the artifact's approved origins, hydrated on read
	// from the decision='allow' rows of artifact_network_origins (exhibit-x87).
	// It is a projection, not a column: writes go through the origin-decision
	// methods on Store (PutArtifact and UpdateArtifact's "network_allowlist"
	// key translate to allow-row writes so the API shape stays unchanged).
	NetworkAllowlist []string `json:"network_allowlist"`
	// DownloadsApproved records the user's first-use approval of the
	// host-mediated download bridge for this artifact. False means the host
	// frame prompts on the next download attempt.
	DownloadsApproved bool `json:"downloads_approved"`
	// ClipboardApproved is the same first-use approval for the clipboard
	// bridge (navigator.clipboard read/write proxied through the host).
	ClipboardApproved bool `json:"clipboard_approved"`
	// LinksApproved is the same first-use approval for the link navigation
	// bridge (av-r0dk): external anchor activations proxied through the host
	// frame and opened in a new tab. False means the host prompts on the
	// artifact's first external-link click.
	LinksApproved bool `json:"links_approved"`
	// CameraApproved and MicrophoneApproved are the same first-use approval for
	// the media gate (av-mv3k): navigator.mediaDevices.getUserMedia in the
	// frame, which asks the host and then settles. Two flags rather than one
	// because the prompt names the devices the artifact actually asked for — a
	// dictation tool granted a microphone must not thereby hold a camera.
	//
	// These two differ from the other three approvals in where they are
	// enforced. A capture device is unreachable from the sandbox's opaque
	// origin and cannot be handed in either (a MediaStreamTrack is not
	// transferable), so the grant is spent on a *top-level* render, and these
	// build that document's Permissions-Policy header. That is what keeps it
	// per-artifact: a browser permission is per-origin, so without the header
	// one approved artifact would hand the camera to every other artifact on
	// the render origin. Neither affects the CSP.
	CameraApproved     bool `json:"camera_approved"`
	MicrophoneApproved bool `json:"microphone_approved"`
	// GeolocationApproved is the same first-use approval for the geolocation
	// gate (av-f446): navigator.geolocation in the frame, which asks the host
	// and then calls the artifact's error callback. Enforced where the device
	// approvals are, and for the same reason: a browser's location grant is
	// per-origin, so this builds the top-level render's Permissions-Policy
	// header rather than anything the frame can be handed. It does not affect
	// the CSP, and approving it approves no capture device.
	GeolocationApproved bool `json:"geolocation_approved"`
	// InferenceApproved is the owner's first-use approval for AI (Exh-zbwk):
	// window.exhibit.ai calls in the frame, which the host performs through
	// POST /api/artifacts/:id/inference. It is the owner's decision that the
	// tool may send text, possibly including saved data, to an AI service, and
	// it is also the owner's consent to spend their own allowance. A named
	// recipient additionally consents for themselves
	// (artifact_inference_consents), because each recipient pays for their
	// own calls. It affects neither the CSP nor the Permissions-Policy.
	InferenceApproved bool `json:"inference_approved"`
	// NetworkUnrestricted switches the network allowlist off for this
	// artifact (Exh-rxbp). While true the render CSP permits every network
	// request (any http, https, ws or wss URL) under each directive the
	// allowlist would otherwise build, and the runtime prompt never asks. The
	// allow and block rows are kept as they were, so turning it back off
	// restores the previous allowlist. Only the owner sets it, from Exhibit's
	// own page and after an explicit confirmation; an agent never can.
	NetworkUnrestricted bool `json:"network_unrestricted"`
	// AgentStatePrivate keeps the artifact's saved data from agents
	// (Exh-uf6a): while true, an agent credential with no conversation choice
	// of its own is refused the state and hosted-action routes. A Modify
	// conversation starts from it and its owner may override it for that
	// conversation. Only the owner sets it, from Exhibit's own page; an agent
	// never can. The artifact's own page still reads and writes its data.
	AgentStatePrivate bool `json:"agent_state_private"`
	// WidgetBlobID is the blob holding this artifact's widget — the small,
	// informative document its gallery card renders (av-fafu). Empty means the
	// artifact has no widget and its card falls back to the default tile. The
	// widget has no identity of its own: it reads this artifact's state and
	// renders under this artifact's CSP allowlist.
	WidgetBlobID string `json:"widget_blob_id"`
	// ShareStateMode says whose state rows a viewer reads and writes on this
	// artifact (av-lrae, given meaning by av-v991): ShareStateOwn, the
	// default, gives each viewer their own; ShareStateShared puts every viewer
	// on the owner's rows — one board, which is what a two-player artifact
	// means. It sits on the artifact rather than on the grant because it is
	// one question with one answer per artifact: per-grant would admit one
	// recipient on their own rows while another wrote the owner's, and "whose
	// board am I on" would stop being answerable on the page.
	//
	// StatePrincipal is the only place this string is read. Nothing else
	// should compare it, so there is one rule rather than one per caller.
	//
	// The owner's share panel writes it through PATCH (av-6xjd); what the
	// value *means* at render time is av-v991's.
	ShareStateMode   string `json:"share_state_mode"`
	ShareAttribution string `json:"share_attribution"`
	// Look is the artifact's portable-UI override (mct-4egj): a canonical
	// look ID, or empty to inherit. Stored outside authored
	// source so unmarked documents keep existing rendering; resolved as
	// artifact override, then the owner's library default
	// (GetLibraryLook), then built-in Folio. Copied on duplication, never
	// written by an agent credential, and readable unscoped by the render
	// surface through the Artifact itself.
	Look string `json:"look"`
	// ShareGrantCount and SharePublicLink are the artifact's sharing state as
	// the gallery card reads it (av-6xjd) — how many accounts hold a grant,
	// and whether its one anonymous link exists.
	//
	// They are computed by artifact reads over share_grants and share_links
	// (Exh-grj9), never persisted or caller-writable.
	//
	// They exist so a library can be *audited*. The failure to design against
	// is the share made months ago and forgotten, so the card's badge has to be
	// ambient — and a badge nothing can compute is no badge at all.
	ShareGrantCount int    `json:"share_grant_count"`
	SharePublicLink bool   `json:"share_public_link"`
	Tags            []*Tag `json:"tags"` // populated on read by GetArtifact/ListArtifacts
	// SourceText is the artifact's body reduced to its visible text (see
	// ExtractSearchText), written into PutArtifact only to seed the
	// artifacts_fts search index (§8.2/§3.3: search over source, not just
	// title). It is never scanned back out by GetArtifact/ListArtifacts —
	// the blob store remains the body's source of truth — so this field is
	// write-only from the caller's perspective.
	SourceText string `json:"-"`
	// Provenance says what produced the artifact's first version. Like
	// SourceText it is write-only: PutArtifact reads it, nothing scans it back.
	// The zero value is an ordinary ingest ("initial").
	Provenance Provenance `json:"-"`
	// InitialHome is an optional staged definition for a new tool.
	InitialHome HomeContent `json:"-"`
	// InitialSetup is staged with a library agent's first source revision.
	InitialSetup *ArtifactSetup `json:"-"`
}

type Collection struct {
	ID      string `json:"id"`
	OwnerID int64  `json:"owner_id"`
	Name    string `json:"name"`
}

// ShareStateOwn is Artifact.ShareStateMode's default: a viewer using a shared
// artifact reads and writes their own state rows, never the owner's — av-q0ub's
// per-viewer isolation, unchanged. ShareStateShared is the opt-out: every
// viewer of the artifact is on the owner's rows, so two people take turns on
// one board and the owner sees the position the other left.
//
// Both are named rather than spelled as literals so the schema default, the write
// path's validation and the render path's branch agree in one place.
const (
	ShareStateOwn    = "own"
	ShareStateShared = "shared"
)

// StatePrincipal answers, for one viewer of this artifact, whose state rows
// they read and write — the user_id artifact_state is keyed by (av-q0ub).
//
// It is the single resolution point for share_state_mode, deliberately: a
// handler that computed the answer for itself could compute it differently on
// the read path and the write path, and the failure mode is one person editing
// another person's board without either of them being told. Callers pass the
// viewer and take what comes back; there is no target parameter to get wrong.
//
// Anything that is not ShareStateShared resolves to the viewer themselves,
// which is what makes an unset mode — a zero-valued Artifact, a row written
// before the column existed — fail towards isolation rather than towards the
// owner's rows.
func (a *Artifact) StatePrincipal(viewer ViewerID) ViewerID {
	if a.ShareStateMode == ShareStateShared {
		return ViewerID(a.OwnerID)
	}
	return viewer
}

// ValidShareStateMode reports whether v is a mode the column may hold. It is a
// function rather than a set literal because both the API handler (which
// answers 400) and UpdateArtifact (which refuses the write) ask it, and the two
// must not be able to disagree about what is storable — the same argument
// ApprovalColumns makes for the capability flags.
func ValidShareStateMode(v string) bool {
	return v == ShareStateOwn || v == ShareStateShared
}

// Canonical portable-UI looks.
// Stored values are the Looks entries; empty means inherit. The constants
// exist so the schema CHECK, the store validation, the API validation and
// the render resolution agree on spelling in one place.
const (
	LookFolio      = "folio"
	LookStudio     = "studio"
	LookGrove      = "grove"
	LookTide       = "tide"
	LookKiln       = "kiln"
	LookIris       = "iris"
	LookNightshade = "nightshade"
)

// Looks lists the canonical portable-UI looks in preference order.
// The gallery and the portable renderer use this list directly.
func Looks() []string {
	return []string{LookFolio, LookStudio, LookGrove, LookTide, LookKiln, LookIris, LookNightshade}
}

// ErrInvalidLook is returned by all writers for an unrecognized look.
var ErrInvalidLook = errors.New(`look must be empty or a canonical look ("` + strings.Join(Looks(), `", "`) + `")`)

// ValidLook reports whether v may be stored as an artifact override or an
// owner library default: empty (inherit) or a canonical look. Both the API
// handler (400) and UpdateArtifact/SetLibraryLook (refuse the write) ask it.
func ValidLook(v string) bool {
	return v == "" || slices.Contains(Looks(), v)
}

// ResolveLook answers which look an artifact renders with: its own override,
// then its owner's library default, then built-in Folio. Unknown values
// resolve towards Folio rather than towards an unrecognized stylesheet, and
// empty inputs inherit. The render surface calls this with the artifact's
// Look and GetLibraryLook's answer for the artifact's owner (the owner's
// settings for shared views, per the portable-ui design).
func ResolveLook(artifactLook, libraryLook string) string {
	if ValidLook(artifactLook) && artifactLook != "" {
		return artifactLook
	}
	if ValidLook(libraryLook) && libraryLook != "" {
		return libraryLook
	}
	return LookFolio
}

// DefaultTagColor is applied to a tag when no color is supplied.
const DefaultTagColor = "#6B7280"

type Tag struct {
	ID      string `json:"id"`
	OwnerID int64  `json:"owner_id"`
	Name    string `json:"name"`
	Color   string `json:"color"`
}

// Origin decision values. Only DecisionAllow reaches the render CSP;
// DecisionBlock is a "don't ask again" marker for the runtime permission
// prompt (exhibit-fr7) and must never widen the policy.
const (
	DecisionAllow = "allow"
	DecisionBlock = "block"
)

// OriginDecision is one user decision about one origin an artifact may
// contact. Source records where the decision came from ("user", "legacy",
// "runtime", …) and is informational only.
type OriginDecision struct {
	Origin    string    `json:"origin"`
	Decision  string    `json:"decision"`
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Share is an artifact's anonymous link. Its unguessable id authorizes /s/:id.
// There is at most one link per artifact; it lives until deleted (av-8ipt).
type Share struct {
	ID         string `json:"id"`
	ArtifactID string `json:"artifact_id"`
}

// Grant names an account allowed to read an artifact. It has no id or URL:
// the composite (artifact, recipient) key is its identity (Exh-grj9).
type Grant struct {
	ArtifactID  string `json:"artifact_id"`
	RecipientID int64  `json:"recipient_id"`
}

// ArtifactShare combines a link or grant with the account it names, which is
// what the owner's share panel actually lists (av-6xjd): a grant is only
// legible as the person it was given to, and revoking one means picking a
// person out of a list.
//
// Recipient is nil for the anonymous link, which names nobody by definition.
// It travels as the whole User rather than a pre-rendered label because who
// counts as a display name is a question the *page* answers — external_id is
// `local:<name>` for a local account and an opaque provider subject for an
// OIDC one, and reducing that to text is presentation, not persistence.
type ArtifactShare struct {
	// ID is set only for the link; RecipientID is set only for grants.
	ID          string `json:"id,omitempty"`
	ArtifactID  string `json:"artifact_id"`
	RecipientID *int64 `json:"recipient_id"`
	Recipient   *User  `json:"recipient"`
}

// AgentKey is an owner's BYO agent provider credential. KeyCiphertext is the
// AES-GCM-sealed API key; the store never sees plaintext (Exh-ky6e).
type AgentKey struct {
	OwnerID       int64     `json:"owner_id"`
	Provider      string    `json:"provider"`
	Model         string    `json:"model"`
	ThinkingLevel string    `json:"thinking_level"` // empty inherits the instance baseline
	KeyCiphertext string    `json:"-"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Agent usage metering (av-2yws). One AgentUsage row is one recorded usage
// event; rows aggregate to per-session and per-owner totals. Tokens are the
// meter and are exact; CostMicros is Pi's price-table estimate of what the
// spend cost, kept because a spend cap is denominated in money (av-99f4) —
// it is not a bill.
const (
	// PaidByPlatform is spend on the instance's own provider credential:
	// platform-mode sessions and guardrail screening (the latter runs on the
	// operator's key even inside a BYO-key session). PaidByUser is a BYO-key
	// session spending its owner's own tokens.
	PaidByPlatform = "platform"
	PaidByUser     = "user"

	// What generated the spend. Guardrail is tagged apart so screening
	// overhead is visible and policy can treat it differently (av-gust).
	UsageSourceModel      = "model"
	UsageSourceTool       = "tool"
	UsageSourceCompaction = "compaction"
	UsageSourceGuardrail  = "guardrail"
	// UsageSourceInference is an artifact's own AI call (Exh-hwjg). Its row
	// names the artifact and the kind, and its OwnerID is the viewer who paid.
	UsageSourceInference = "artifact_inference"

	// Where a row's CostMicros came from. Provider: the provider reported it.
	// Catalog: Pi's price table estimated it from tokens. None: no usage was
	// reported, which is unknown spend rather than zero spend.
	CostSourceProvider = "provider"
	CostSourceCatalog  = "catalog"
	CostSourceNone     = "none"
)

// AgentUsage is one recorded usage event, attributed to the owner and session
// that spent it (av-2yws).
type AgentUsage struct {
	OwnerID   int64
	SessionID string
	Provider  string
	Model     string
	PaidBy    string // PaidByPlatform or PaidByUser
	Source    string // UsageSource*

	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostMicros       int64

	// ArtifactID and Kind are set on inference rows only (Exh-hwjg).
	ArtifactID string
	Kind       string
	// CostSource is one of CostSource*; empty records as catalog, which is
	// what every agent row has always been.
	CostSource string
}

// UsageTotals is an aggregate over recorded usage rows.
type UsageTotals struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostMicros       int64
}

// Add folds one event into a running total.
func (t *UsageTotals) Add(u AgentUsage) {
	t.InputTokens += u.InputTokens
	t.OutputTokens += u.OutputTokens
	t.CacheReadTokens += u.CacheReadTokens
	t.CacheWriteTokens += u.CacheWriteTokens
	t.CostMicros += u.CostMicros
}

// OwnerID and ViewerID name the two principals the state methods below take.
// Both hold a users.id value and are numerically interchangeable as plain
// int64, which is exactly what let a caller transpose them and still
// compile despite the doc comment's claim otherwise. Distinct types close
// that gap: passing one where the other belongs is now a compile error, not
// a silent cross-tenant read.
type OwnerID int64
type ViewerID int64

type ListOptions struct {
	// OwnerID scopes the listing to one owner. It is not optional: the zero
	// value matches no owner, so a caller that forgets it gets an empty list
	// rather than everyone's library.
	OwnerID     int64
	Query       string
	Tags        []string
	Collections []string
	// CollectionIDs requires membership in every given collection by stable ID.
	CollectionIDs []string
	// MatchAllFilters requires every named tag and collection, rather than any per axis.
	MatchAllFilters bool
	// SharedOnly keeps artifacts with a link or at least one grant. It never
	// changes the owner scope.
	SharedOnly bool
	Limit      int
	Offset     int
}

// SharedListOptions filters a viewer's incoming grants. Tags and collections
// belong to the artifact's owner; this space filters by owner instead.
type SharedListOptions struct {
	OwnerIDs []int64
	Query    string
	Limit    int
	Offset   int
}

type SharedArtifact struct {
	*Artifact
	OwnerName string
}

type SharedOwner struct {
	ID    int64
	Name  string
	Count int
}

// ArtifactSnapshot is a staged refetch ready to commit. Empty SourceBlobID
// preserves the body and source text. Nil Assets preserves the asset generation;
// otherwise GenerationID names the replacement generation.
type ArtifactSnapshot struct {
	Provenance
	ExpectedSourceRevision *string
	SourceBlobID           string
	SourceText             string
	GenerationID           string
	Assets                 []ArtifactAsset
}

// Store is the seam between handlers and persistence (architecture §3.3).
//
// # Owner scoping (av-ep8k)
//
// Every method that names an artifact takes the requesting owner and filters
// on it *in SQL* — for the artifact-child tables (state, origin decisions,
// transcripts, shares, collection membership) through the owner-scoped EXISTS
// subquery the tag joins use. Ownership is therefore a property of the query,
// not a pre-check a future caller can forget to perform.
//
// The invariant these methods hold: **another owner's id is indistinguishable
// from an id that does not exist.** A cross-tenant read returns the same
// (nil, nil) a missing row does; a cross-tenant write returns ErrNotFound.
// Neither ever returns a permission error, because "you may not touch this"
// confirms the row exists and turns the API into a membership oracle over
// artifact ids.
//
// The unscoped accessors are the deliberate, greppable exceptions — see
// their doc comments.
type Store interface {
	ArtifactStore
	MobileStore
	VersionStore
	AssetStore
	BlobQueueStore
	OriginStore
	CollectionStore
	TagStore
	StateStore
	AgentStore
	AttachmentStore
	InferenceStore
	ShareStore
	StorageAccountingStore
	AgentGrantStore
	LifecycleStore
	IdentityStore
	CredentialStore
	AdminStore
	EntitlementStore
	AccountStore
	RenderReader
}

// RenderReader exposes the unscoped reads reserved for the render surface.
type RenderReader interface {
	// GetArtifactUnscoped resolves an artifact with no owner check. It exists
	// for the render surface and the share path, which have no session and no
	// owner in context: on RENDER_ORIGIN authorization is the signed render
	// token (av-c5aq) or the share row itself (architecture §7), not an owner
	// comparison. The name is long and explicit so `grep Unscoped` enumerates
	// the entire un-owner-scoped read surface.
	GetArtifactUnscoped(ctx context.Context, id string) (*Artifact, error)
	// The two Unscoped reads are the render surface's, and carry the same
	// exception GetArtifactUnscoped does: a share serves an artifact to
	// someone with no account, so there is no owner to scope by. Neither
	// exposes more than the render already does — they are the bytes the
	// served document is about to fetch — and the asset lookup still takes
	// the artifact id, so one artifact cannot address another's.
	ArtifactAssetsUnscoped(ctx context.Context, artifactID string) ([]ArtifactAsset, error)
	GetArtifactAssetUnscoped(ctx context.Context, artifactID, assetID string) (*ArtifactAsset, error)
	// GetAnonymousShareUnscoped resolves an artifact's *anonymous link* with
	// no owner check — the second deliberate exception. `GET /s/:id` is
	// answered for anyone holding the link, because there the row is the
	// authorization (architecture §7) and there is no owner to compare
	// against by design.
	//
	// It queries share_links only; grants have no id (Exh-grj9). Keep callers
	// inside internal/render so the unscoped read surface stays auditable.
	GetAnonymousShareUnscoped(ctx context.Context, id string) (*Share, error)
}

// RenderStore is the read-only persistence surface used by rendering. It re-declares scoped methods to avoid embedding broader write interfaces.
type RenderStore interface {
	RenderReader
	GetArtifact(ctx context.Context, ownerID int64, id string) (*Artifact, error)
	GetVersionView(ctx context.Context, ownerID int64, artifactID string, seq int) (*VersionView, error)
	GetState(ctx context.Context, ownerID OwnerID, artifactID string, viewerID ViewerID) (map[string]string, error)
	ListOriginDecisions(ctx context.Context, ownerID int64, artifactID string) ([]OriginDecision, error)
	// GetLibraryLook is the owner's library-default look (mct-4egj). It
	// lives on the render surface explicitly so a look read is a normal
	// store read, not an optional capability probe: absence is inherit,
	// failure degrades to inherit, and a look never fails a document.
	GetLibraryLook(ctx context.Context, ownerID OwnerID) (string, error)
}

// ArtifactStore manages artifacts with owner-scoped writes and viewer-resolved reads.
type ArtifactStore interface {
	// Artifacts. PutArtifact takes the owner from a.OwnerID.
	PutArtifact(ctx context.Context, a *Artifact) error
	GetArtifactSetup(ctx context.Context, ownerID int64, artifactID string) (*ArtifactSetup, error)
	ApplyArtifactSetup(ctx context.Context, ownerID int64, artifactID, setupID string, choice SetupChoice) error
	ArtifactPermissions(ctx context.Context, ownerID int64, artifactID, site, reviewKind string) (*PermissionState, error)
	PermissionSites(ctx context.Context, ownerID int64, artifactID string, q PermissionSiteQuery) ([]PermissionSite, error)
	ApprovePermission(ctx context.Context, ownerID int64, artifactID, kind, site, expected string) error
	RuntimePromptRevision(ctx context.Context, viewer int64, artifactID, kind string) (string, error)
	ApproveRuntimePrompt(ctx context.Context, viewer int64, artifactID, kind, expected, expectedDeclaration string) error
	DuplicateArtifact(ctx context.Context, ownerID int64, sourceID string, duplicate ArtifactDuplicate) (bool, error)
	// GetArtifact returns (nil, nil) when the artifact does not exist *or*
	// belongs to another owner — the two cases are deliberately identical
	// (see the type comment). Handlers turn nil into 404.
	GetArtifact(ctx context.Context, ownerID int64, id string) (*Artifact, error)
	// GetArtifactReadableBy resolves an artifact a *viewer* may read: their
	// own, or one a grant row names them on (av-lrae). It is the third and
	// last member of this family, and the one that admits a non-owner.
	//
	// It is a separate accessor rather than a wider predicate inside
	// GetArtifact, and that is the whole design. Widening the owner-scoped
	// EXISTS subquery to "owner, or named on a live grant" is one change every
	// artifact-scoped query picks up — DELETE, the body rewrite, the origin
	// decisions, share revocation — so a recipient would silently inherit the
	// ability to destroy the artifact they were shown. Deny-by-default,
	// naming only the paths a recipient may use, is the shape
	// agentSubResources and public mode's route allowlist already take, for
	// this reason.
	//
	// It takes a ViewerID, not an owner, and the distinct type is load-bearing:
	// two principals now exist per request (the OWNER authorizes and may
	// mutate; the VIEWER may read, and writes state under their own id), and
	// passing one where the other belongs must not compile. What it grants is
	// in its name — reading. Nothing here is a route to mutation.
	//
	// A viewer with no grant reads exactly like an artifact that does not
	// exist: (nil, nil), which handlers render as 404. Never a 403, for the
	// reason in this type's comment.
	GetArtifactReadableBy(ctx context.Context, viewerID ViewerID, id string) (*Artifact, error)
	ListArtifacts(ctx context.Context, opts ListOptions) ([]*Artifact, error)
	// ListArtifactsSharedWith lists incoming grants, excluding the viewer's
	// own artifacts, in the same order and with the same search/paging as
	// ListArtifacts. Like GetArtifactReadableBy, it includes disabled owners.
	ListArtifactsSharedWith(ctx context.Context, viewer ViewerID, opts SharedListOptions) ([]*SharedArtifact, error)
	// SearchArtifactsReadableBy searches owned artifacts and incoming grants in
	// one stable page. Anonymous links alone do not authorize discovery.
	SearchArtifactsReadableBy(ctx context.Context, viewer ViewerID, query string, limit, offset int) ([]*SharedArtifact, error)
	ListViewerGallery(ctx context.Context, viewer ViewerID, opts ViewerGalleryOptions) ([]*SharedArtifact, error)
	SetArtifactStarred(ctx context.Context, viewer ViewerID, id string, starred bool) error
	RecordArtifactOpened(ctx context.Context, viewer ViewerID, id string) error
	ArtifactPreferences(ctx context.Context, viewer ViewerID, ids []string) (map[string]ArtifactPreference, error)
	ListArtifactActivity(ctx context.Context, ownerID int64, limit, offset int) ([]ArtifactActivity, error)
	// SharedWithOwners counts incoming artifacts per owner, ordered by display
	// name then ID. SpaceCounts counts incoming artifacts and owned artifacts
	// with any share, respectively; neither count depends on list filters.
	SharedWithOwners(ctx context.Context, viewer ViewerID) ([]SharedOwner, error)
	SpaceCounts(ctx context.Context, viewer ViewerID) (sharedWith, sharedBy int, err error)
	UpdateArtifact(ctx context.Context, ownerID int64, id string, updates map[string]any) error
	// GetLibraryLook resolves an owner's library-default look (mct-4egj):
	// a canonical look ID, or empty to inherit (built-in Folio). No
	// row — including a no-login instance whose owner 1 has no users row —
	// reads as empty, never as an error. The render surface calls this with
	// the artifact's owner for shared views, so an anonymous or granted
	// reader sees the owner's presentation rather than their own.
	// OwnerID is the store's distinct owner principal type, not a plain
	// int64, so passing a viewer where an owner belongs does not compile.
	GetLibraryLook(ctx context.Context, ownerID OwnerID) (string, error)
	// SetLibraryLook upserts an owner's library-default look. Empty clears
	// it back to inherit. Rejects anything ValidLook rejects.
	SetLibraryLook(ctx context.Context, ownerID OwnerID, look string) error
	SetLibraryLookAndThemeChoices(ctx context.Context, ownerID OwnerID, artifactID, sessionID, title, look, choices string) error
	// ReplaceArtifactSnapshot atomically switches the body, asset generation,
	// search text and timestamp, and queues superseded blobs for deletion.
	// All new blobs must already be stored. An empty SourceBlobID keeps the
	// body; nil Assets keeps the current generation.
	ReplaceArtifactSnapshot(ctx context.Context, ownerID int64, id string, snapshot ArtifactSnapshot) ([]string, error)
	// DeleteArtifact removes the artifact and returns the blob ids it queued
	// for deletion. It enqueues inside the transaction that dropped the
	// reference, and only for a blob no remaining row names (blobqueue.go) —
	// every version of the artifact is among the rows dropped, so every blob
	// only they named is queued. The caller hands what comes back to
	// DrainBlobDeletions.
	DeleteArtifact(ctx context.Context, ownerID int64, id string) ([]string, error)
}

// VersionStore manages artifact versions scoped to their owner.
type VersionStore interface {
	// Version history (migration 032, versions.go). Every change to an
	// artifact's body or widget goes through CommitVersion or RestoreVersion —
	// there is no other writer of source_blob_id or widget_blob_id — and each
	// snapshots the state of the version it replaces in the same transaction.
	// All four are owner-scoped like the rest of the artifact's children:
	// another owner's artifact has no history to read and cannot be written to.
	VersionAssets(ctx context.Context, ownerID int64, artifactID string, seq int) ([]ArtifactAsset, error)
	ListVersions(ctx context.Context, ownerID int64, artifactID string) ([]Version, error)
	// HeadVersionSeq is the sequence number of the artifact's current version;
	// 0 when it has none to name (not the owner's, or not there).
	HeadVersionSeq(ctx context.Context, ownerID int64, artifactID string) (int, error)
	GetVersion(ctx context.Context, ownerID int64, artifactID string, seq int) (*Version, error)
	// GetVersionView is what looking at an earlier version shows — its body and
	// the data it left behind — and writes nothing. The head is ErrAlreadyCurrent.
	GetVersionView(ctx context.Context, ownerID int64, artifactID string, seq int) (*VersionView, error)
	CommitVersion(ctx context.Context, ownerID int64, artifactID string, c VersionChange) (*Version, error)
	RestoreVersion(ctx context.Context, ownerID int64, artifactID string, seq, expectedHead int, p Provenance, sourceText string) (*Version, error)
}

// AssetStore manages artifact assets scoped to their owner.
type AssetStore interface {
	// Out-of-line assets (av-20fk): the binary payloads a page fetches at run
	// time, stored as blobs of their own rather than base64 inside the body.
	//
	// ReplaceArtifactAssets installs one ingest's or refetch's worth as the
	// artifact's current generation and retires the previous set, returning
	// what it queued for deletion. Replacing rather than appending is what
	// stops a repeated refetch accumulating a full set every time.
	ReplaceArtifactAssets(ctx context.Context, ownerID int64, artifactID, generationID string, assets []ArtifactAsset) ([]string, error)
	// Imports replace data atomically and refuse a nonempty target unless replace is true.
	ImportArtifactAssets(ctx context.Context, ownerID int64, artifactID, generationID string, assets []ArtifactAsset, replace bool) ([]string, error)
	ListArtifactAssets(ctx context.Context, ownerID int64, artifactID string) ([]ArtifactAsset, error)
	// GetArtifactAsset resolves current or historical asset IDs for the owner.
	GetArtifactAsset(ctx context.Context, ownerID int64, artifactID, assetID string) (*ArtifactAsset, error)
	DeleteArtifactAsset(ctx context.Context, ownerID int64, artifactID, assetID string) ([]string, error)
}

// BlobQueueStore manages the instance-wide queue of unreferenced blobs.
type BlobQueueStore interface {
	// QueueUnreferencedBlobs condemns unused staged blobs after a failed write.
	// Referenced blobs are skipped, including shared content-addressed assets.
	QueueUnreferencedBlobs(ctx context.Context, ids []string) ([]string, error)

	// The blob deletion queue (av-8gyd). Rows and bytes live in two stores
	// that cannot commit together, so the *intent* to remove the bytes is
	// recorded in the transaction that removed the rows, and these three
	// finish the job: drain what one operation just enqueued (synchronously,
	// after it) or drain the whole queue at startup, which is where a crashed
	// process's leftovers are reclaimed. Draining is idempotent, so repeating
	// one costs nothing.
	//
	// None of the three takes an owner, and none can: a blob id reaches the
	// queue only once the last row naming it — and with it the last record of
	// whose it was — has been deleted.
	PendingBlobDeletions(ctx context.Context) ([]string, error)
	DrainBlobDeletions(ctx context.Context, blobs BlobDeleter, ids []string) (int, error)
	DrainAllBlobDeletions(ctx context.Context, blobs BlobDeleter) (int, error)

	// LockBlobs excludes a caller that is about to write bytes and commit a
	// row naming them from the drain that is about to unlink those same bytes
	// (bloblock.go). It belongs on this interface rather than inside the store
	// because the two halves of that race live in different packages: the
	// drain is here, and writing an asset's bytes before referencing them is
	// the API's ingest path. A caller holds it across [write bytes … commit
	// the referencing row] and — since the database runs on one connection —
	// never takes it while already inside a transaction.
	//
	// Only content-addressed ids can lose this race, since only they can be
	// referenced again after being condemned; a caller minting a fresh id has
	// nothing to exclude and need not call this.
	LockBlobs(ids ...string) func()
}

// OriginStore manages network origin decisions scoped to an artifact owner.
type OriginStore interface {
	// Network origin decisions (exhibit-x87). ListOriginDecisions returns
	// every decision for an artifact, allow and block alike, ordered by
	// origin. AllowedOrigins is the CSP's read path: the origins of the
	// decision='allow' rows only. SetOriginDecision upserts one origin's
	// decision (the (artifact, origin) primary key means an origin can never
	// hold two decisions). ReplaceAllowedOrigins makes the allow set exactly
	// origins — it upserts those and deletes the artifact's other *allow*
	// rows, deliberately leaving block rows untouched so a caller that only
	// knows the allowlist (the edit page's single PATCH) can never silently
	// clear a "don't ask again" decision.
	//
	// All are owner-scoped on the artifact: another owner's artifact has
	// no decisions to read and cannot be written to (ErrNotFound).
	ListOriginDecisions(ctx context.Context, ownerID int64, artifactID string) ([]OriginDecision, error)
	AllowedOrigins(ctx context.Context, ownerID int64, artifactID string) ([]string, error)
	SetOriginDecision(ctx context.Context, ownerID int64, artifactID, origin, decision, source string) error
	// A runtime prompt can only fill an undecided site on the source that raised it.
	SetRuntimeOriginDecision(ctx context.Context, ownerID int64, artifactID, revision, setupID, origin, decision string) error
	DeleteOriginDecision(ctx context.Context, ownerID int64, artifactID, origin string) error
	ReplaceAllowedOrigins(ctx context.Context, ownerID int64, artifactID string, origins []string, source string) error
}

// CollectionStore manages collections scoped to their owner.
type CollectionStore interface {
	// Collections. The membership writes require both the artifact and the
	// collection to belong to ownerID, so a shared id can never link one
	// owner's artifact into another's shelf.
	CreateCollection(ctx context.Context, c *Collection) error
	ListCollections(ctx context.Context, ownerID int64) ([]*Collection, error)
	AddArtifactToCollection(ctx context.Context, ownerID int64, artifactID, collectionID string) error
	RemoveArtifactFromCollection(ctx context.Context, ownerID int64, artifactID, collectionID string) error
}

// TagStore manages tags scoped to their owner.
type TagStore interface {
	// Tags. All mutations are owner-scoped: rows belonging to another owner
	// are treated as nonexistent (ErrNotFound). Tag names are unique per
	// owner (ErrDuplicateName on conflict).
	CreateTag(ctx context.Context, t *Tag) error
	ListTags(ctx context.Context, ownerID int64) ([]*Tag, error)
	// UpdateTag renames and/or recolors a tag; a nil name or color leaves
	// that field unchanged. Returns the updated tag.
	UpdateTag(ctx context.Context, ownerID int64, id string, name, color *string) (*Tag, error)
	// DeleteTag removes the tag globally; its artifact associations are
	// removed via ON DELETE CASCADE.
	DeleteTag(ctx context.Context, ownerID int64, id string) error
	AddArtifactTag(ctx context.Context, ownerID int64, artifactID, tagID string) error
	// RemoveArtifactTag detaches a tag from an artifact; ErrNotFound if the
	// pairing did not exist.
	RemoveArtifactTag(ctx context.Context, ownerID int64, artifactID, tagID string) error
}

// StateStore manages artifact state scoped to owner or resolved viewer.
type StateStore interface {
	ActionStore
	// AgentStatePrivate reports the owner's default for agents and this
	// artifact's saved data (Exh-uf6a). An artifact outside ownerID's library
	// reads as false, so the route that asked answers its own 404.
	AgentStatePrivate(ctx context.Context, ownerID int64, artifactID string) (bool, error)
	CompareStateAsViewer(context.Context, ViewerID, string, StateEdit) error
	ImportState(ctx context.Context, ownerID int64, artifactID string, state map[string]string, replace bool) error

	// State. These methods take TWO principals, because they answer two
	// different questions (av-q0ub):
	//
	//   ownerID — may this caller reach this artifact at all? Authorization,
	//             enforced as the same owner-scoped EXISTS predicate every
	//             other artifact-child method here uses, so a foreign artifact
	//             id stays indistinguishable from one that does not exist.
	//   userID  — whose rows? Selection: the viewer the state belongs to,
	//             stored as artifact_state.user_id. It comes from the signed
	//             render token on the render path (av-c5aq) and from the
	//             session on the API path (av-30rj).
	//
	// Today every caller passes the same value for both, because the only
	// principal that can reach an artifact is its owner. They diverge the
	// moment a non-owner may view a shared artifact (av-7k7b) — which is why
	// they are two parameters rather than one, and why artifactID sits between
	// them: transposing the two is then a compile error rather than a
	// cross-tenant read.
	//
	// DeleteState and ClearState are deliberately idempotent — the caller's
	// intent is "this key must not exist" / "no state of mine must remain",
	// which a missing row already satisfies. That matters because their
	// callers (the state inspector's delete, and the storage shim's
	// removeItem/clear write-through) routinely fire on keys the server never
	// saw. Neither scoping changes that: another owner's artifact, and another
	// viewer's rows, hold nothing *this* caller can remove, so the deletes
	// stay silent no-ops there too and those rows survive untouched.
	GetState(ctx context.Context, ownerID OwnerID, artifactID string, userID ViewerID) (map[string]string, error)
	// CountStateKeys is GetState's row count without reading the values:
	// the edit page shows how many keys an artifact holds before the
	// inspector's cold load, and values can be megabytes apiece.
	CountStateKeys(ctx context.Context, ownerID OwnerID, artifactID string, userID ViewerID) (int, error)
	SetState(ctx context.Context, ownerID OwnerID, artifactID string, userID ViewerID, key, value string) error
	DeleteState(ctx context.Context, ownerID OwnerID, artifactID string, userID ViewerID, key string) error
	ClearState(ctx context.Context, ownerID OwnerID, artifactID string, userID ViewerID) error

	// State, as a VIEWER (av-v991). The parallel path a granted non-owner
	// reaches state through, standing to the four methods above exactly as
	// GetArtifactReadableBy stands to GetArtifact: a second accessor
	// authorized by the grant predicate, never a widening of the owner-scoped
	// one. Everything else an owner-scoped query guards stays refused —
	// TestAGrantDoesNotWidenAnyOwnerScopedMethod walks that, and names state
	// as the one exception it was decided to make.
	//
	// It is the exception because the epic's central promise is that a
	// recipient may *use* a shared artifact, and a tool whose saved data
	// evaporates on reload is not usable. Reading it was already theirs
	// (av-6axy inlines the viewer's rows); this is the write half.
	//
	// **One principal, not two.** The owner-scoped four take (ownerID
	// authorizes, userID selects); these take the viewer alone, because a
	// viewer writing on somebody else's artifact can only ever write on their
	// own behalf. Collapsing the parameters makes that structural instead of a
	// rule every caller has to remember — there is no second principal to pass
	// wrongly, and no way to spell "write as somebody else".
	//
	// Which rows they touch is resolved inside, from the artifact's
	// share_state_mode (Artifact.StatePrincipal): their own under
	// ShareStateOwn, the owner's under ShareStateShared. The caller names no
	// target, so no handler can pick the wrong one.
	//
	// An artifact this viewer may not reach reads as empty and refuses a write
	// with ErrNotFound — the same shapes the owner-scoped four use, for the
	// same reason (a 403 would confirm the row exists). The two deletes stay
	// idempotent through it: rows the caller cannot reach are not rows they
	// asked to have removed, so an unreachable artifact is a silent no-op
	// rather than an error.
	GetStateAsViewer(ctx context.Context, viewerID ViewerID, artifactID string) (map[string]string, error)
	SetStateAsViewer(ctx context.Context, viewerID ViewerID, artifactID, key, value string, version ...int) error
	DeleteStateAsViewer(ctx context.Context, viewerID ViewerID, artifactID, key string, version ...int) error
	ClearStateAsViewer(ctx context.Context, viewerID ViewerID, artifactID string, version ...int) error
	// StatePrincipalAsViewer is the resolution the four above make, exposed
	// for an open page's change stream (Exh-1axc). It returns whose rows this
	// viewer sees and whether they own the artifact, or ErrNotFound if they
	// cannot reach it.
	StatePrincipalAsViewer(ctx context.Context, viewerID ViewerID, artifactID string) (principal ViewerID, isOwner bool, err error)
}

// AgentStore manages agent credentials, transcripts and usage with owner-scoped operations where applicable.
type AgentStore interface {
	// Agent (Exh-yvhp). SetAgentKey upserts the owner's single configured
	// provider key; GetAgentKey returns nil when none is set.
	SetAgentKey(ctx context.Context, k *AgentKey) error
	GetAgentKey(ctx context.Context, ownerID int64) (*AgentKey, error)
	DeleteAgentKey(ctx context.Context, ownerID int64) error
	// Agent conversations kept with an artifact (av-y7td), one per session.
	// SaveTranscript upserts one, stamping it with the artifact's head
	// version as of that moment; an artifact that is not the owner's is
	// ErrNotFound. ListTranscripts returns them newest first as summaries —
	// never the stored file, which can be megabytes. GetTranscript returns one
	// whole, or (nil, nil) when it does not exist or is not the owner's.
	SaveTranscript(ctx context.Context, ownerID int64, t Transcript) error
	ListTranscripts(ctx context.Context, ownerID int64, artifactID string) ([]Transcript, error)
	GetTranscript(ctx context.Context, ownerID int64, artifactID, sessionID string) (*Transcript, error)
	// SetTranscriptStatePrivate records a kept conversation's privacy choice
	// between saves (Exh-uf6a); a conversation not kept yet is left alone.
	SetTranscriptStatePrivate(ctx context.Context, ownerID int64, artifactID, sessionID string, private bool) error
	SetTranscriptThemeChoices(ctx context.Context, ownerID int64, artifactID, sessionID, title, choices string) error

	// Agent usage metering (av-2yws). RecordAgentUsage appends one usage
	// event. The three sums below are the three questions spend enforcement
	// asks (av-99f4), each with its filtering rule baked in, so no gate
	// composes them itself and gets one case wrong:
	//
	//   OwnerAgentSpend — one owner's platform-paid agent spend since a
	//   time: what the per-owner budget meters. BYO-key rows (their own
	//   money) and guardrail overhead (the operator's cost of doing
	//   business, backstopped by the instance ceiling) are excluded.
	//
	//   SessionAgentSpend — one session's own agent spend, guardrail rows
	//   excluded: what the per-session ceiling meters.
	//
	//   InstanceAgentSpend — every platform-paid row since a time,
	//   guardrail included, whatever session it came from: the operator's
	//   total exposure, what the instance ceiling meters (owner-less by
	//   design — see the owner-scope exemption beside it). Guardrail spend
	//   is counted here and nowhere else.
	RecordAgentUsage(ctx context.Context, u AgentUsage) error
	OwnerAgentSpend(ctx context.Context, ownerID int64, since time.Time) (UsageTotals, error)
	SessionAgentSpend(ctx context.Context, ownerID int64, sessionID string) (UsageTotals, error)
	InstanceAgentSpend(ctx context.Context, since time.Time) (UsageTotals, error)
}

// AttachmentStore manages private Modify conversation files and their
// History bindings (Exh-b81t). Every method is scoped to the owning artifact
// and conversation; another owner, artifact or session reads as absent and
// writes as ErrNotFound, never a permission oracle.
type AttachmentStore interface {
	// StageAttachments records newly uploaded files as staged for one owned
	// artifact and conversation, before the first transcript row exists. The
	// caller holds the owner's storage lock and any blob locks for the fresh
	// blobs. Staged rows count toward this owner's storage usage until they are
	// promoted by SaveTranscript, released, expired or tombstoned.
	StageAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, uploads []NewAttachment, expiresAt time.Time) error
	// GetAttachment returns one upload in scope, including its internal blob
	// reference and lifecycle status, or (nil, nil) when absent or foreign. A
	// removed attachment remains with status unavailable so callers can show
	// its marker without opening a blob.
	GetAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) (*Attachment, error)
	// ListAttachments returns every upload record in scope, oldest first,
	// including staged and unavailable entries.
	ListAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]Attachment, error)
	// ListAttachmentTurns returns the ordered accepted attachment entries from
	// saved History, with safe summary metadata and unavailable markers. It
	// never reads blobs or a Pi session file.
	ListAttachmentTurns(ctx context.Context, ownerID int64, artifactID, sessionID string) ([]AttachmentTurn, error)
	// TombstoneAttachment is the owner's confirmed removal across uses in this
	// conversation: saved bindings stay and show unavailable, the blob
	// reference is dropped and its bytes are queued for deletion. Staged
	// uploads are refused with ErrAttachmentInUse; repeating on an unavailable
	// record is an idempotent success. Returns queued blob ids for
	// DrainBlobDeletions.
	TombstoneAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) ([]string, error)
	// DeleteAttachment permanently deletes a staged upload or an unbound
	// unavailable marker and returns queued blob ids. A saved upload, or one
	// still used by a History turn, is ErrAttachmentInUse.
	DeleteAttachment(ctx context.Context, ownerID int64, artifactID, sessionID, attachmentID string) ([]string, error)
	// ReleaseStagedAttachments discards unaccepted staged uploads after
	// refusal, cancellation or a lost request. Empty ids releases all staged
	// records in scope; otherwise only named staged ids are removed. Saved and
	// unavailable records are untouched. Returns queued blob ids.
	ReleaseStagedAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, ids []string) ([]string, error)
	// ExpireStagedAttachments releases this owner's staged uploads whose lease
	// is at or before now, except protected ids belonging to live turns or
	// pending transcript saves. Returns queued blob ids.
	ExpireStagedAttachments(ctx context.Context, ownerID int64, now time.Time, protectedIDs []string) ([]string, error)
	// ExpireAllStagedAttachments is the process-wide startup janitor for
	// abandoned staged uploads across every owner. Protected ids are live
	// turns or pending saves. Returns queued blob ids.
	ExpireAllStagedAttachments(ctx context.Context, now time.Time, protectedIDs []string) ([]string, error)
}

// InferenceStore manages inference consent and usage scoped to viewer or payer.
type InferenceStore interface {
	// Artifact inference (Exh-zue3). See inference.go in this package.
	OwnerInferenceSpend(ctx context.Context, ownerID int64, since time.Time) (UsageTotals, error)
	InferenceUsageByArtifact(ctx context.Context, payerID int64, since time.Time) ([]InferenceUsage, error)
	HasInferenceConsent(ctx context.Context, viewerID ViewerID, artifactID string) (bool, error)
	SetInferenceConsent(ctx context.Context, viewerID ViewerID, artifactID string, allowed bool) error
	ListInferencePermissions(ctx context.Context, viewerID ViewerID) ([]InferencePermission, error)
}

// ShareStore manages owner-scoped shares and viewer-resolved access.
type ShareStore interface {
	// ArtifactIDForShareLinkReadableBy maps a live anonymous link to its
	// artifact ID, but only for a viewer who owns the artifact or holds a
	// grant. Everyone else, and every dead link, reads "". It is how the
	// app-origin link sends a signed-in reader to their own artifact page.
	ArtifactIDForShareLinkReadableBy(ctx context.Context, viewerID ViewerID, shareID string) (string, error)

	// Shares are created, listed and revoked by the artifact's owner.
	// Anonymous links and grants are independent: revoking a link leaves all
	// grants intact. Grants are revoked only by artifact and recipient.
	//
	// Creation paths are explicit: CreateGrant returns ErrInvalidRecipient
	// for a nonpositive recipient id. Only CreateAnonymousLink publishes an
	// artifact without an account.
	// Both return ErrDuplicateShare for a second link or a repeated grant.
	CreateGrant(ctx context.Context, ownerID int64, artifactID string, recipientID int64) (*Grant, error)
	CreateAnonymousLink(ctx context.Context, ownerID int64, artifactID string) (*Share, error)
	// DeleteGrant addresses a grant by artifact and recipient, never its row id.
	// A missing grant returns ErrNotFound, matching DeleteShare.
	DeleteGrant(ctx context.Context, ownerID int64, artifactID string, recipientID int64) error
	// GetShare resolves only an owner's anonymous link by id; missing ids
	// and ids owned by someone else return (nil, nil). Grants have no id.
	GetShare(ctx context.Context, ownerID int64, id string) (*Share, error)
	// ListArtifactShares is the enumeration half of sharing (av-6xjd): every
	// share of one artifact: link first, then grants by creation time (recipient
	// id breaks millisecond ties), each grant carrying the account it names.
	// Owner-scoped like the two above, because who an artifact has been given to is the owner's business and nobody else's —
	// a recipient can see the artifact, never the guest list.
	//
	// It loads recipients from users in one query rather than leaving the
	// caller to resolve each id separately.
	ListArtifactShares(ctx context.Context, ownerID int64, artifactID string) ([]ArtifactShare, error)
	// ReplaceAnonymousLink rotates an artifact's public link: it deletes the
	// existing one, if any, and mints newID in its place, in ONE transaction.
	//
	// One transaction because "replace" is one decision and its two halves
	// fail differently. A leaked link wants rotating, and the sequence a
	// caller would otherwise write — delete, then create — leaves the artifact
	// with *no* link when the second half fails, which is a worse outcome than
	// either the old link or a new one. The unique index forbids doing it the
	// other way round (mint first, then delete), so the atomicity has to come
	// from here.
	ReplaceAnonymousLink(ctx context.Context, ownerID int64, artifactID, newID string) (*Share, error)
	// DeleteShare revokes only an owner-scoped anonymous link. Grant ids,
	// missing ids and links owned by someone else return ErrNotFound.
	DeleteShare(ctx context.Context, ownerID int64, id string) error
}

// StorageAccountingStore manages instance blob sizes and owner-scoped storage usage.
type StorageAccountingStore interface {
	// --- Storage accounting (av-fw1b) ----------------------------------
	// How many bytes an owner is holding. A length is recorded where the
	// bytes are written; the total is derived on read by joining those
	// lengths to the rows that reference them, so there is no counter to
	// drift. Nothing here refuses anything — limits are av-10bw's.
	// sqlite_storage.go carries the reasoning, including why a shared blob
	// is charged in full to every referencing owner.

	// RecordBlobSize persists a blob's byte length; idempotent by upsert,
	// since bodies are rewritten in place under the same blob id.
	RecordBlobSize(ctx context.Context, blobID string, bytes int64) error
	// ForgetBlobSizes drops the lengths of blob ids nothing references any
	// more. Ids that are still referenced by *anyone* are left alone, so a
	// caller may pass every id it just deleted without knowing which were
	// shared. Idempotent.
	ForgetBlobSizes(ctx context.Context, blobIDs []string) error
	// StorageUsage is the owner's total stored bytes, in one query and
	// without touching the blob store.
	StorageUsage(ctx context.Context, ownerID int64) (int64, error)
	// ProjectStorageUsage returns current usage and the additional bytes in
	// blobs not already referenced by this owner. Missing lengths are an error:
	// a quota must not treat unknown usage as free space.
	ProjectStorageUsage(ctx context.Context, ownerID int64, blobs map[string]int64) (current, additional int64, err error)
	// ProjectAssetReplacementUsage projects a complete swap of this artifact's
	// current assets. References in other artifacts and saved versions remain
	// charged. The returned additional bytes may be negative.
	ProjectAssetReplacementUsage(ctx context.Context, ownerID int64, artifactID string, blobs map[string]int64) (current, additional int64, err error)
	// LockStorage serializes an owner's quota check through the referencing
	// commit. Take it before any blob locks or database transaction.
	LockStorage(ownerID int64) func()
}

// AgentGrantStore manages owner-scoped agent grants and resolves credentials by digest.
type AgentGrantStore interface {
	// Durable credentials for external agents, scoped to the owner's library.
	// Only token digests enter the store; resolution establishes the owner in auth.
	CreateAgentGrant(ctx context.Context, ownerID int64, label, client, tokenHash string) (*AgentGrant, error)
	// CreateAgentGrantForUser atomically requires an existing enabled owner;
	// missing and disabled users return ErrNotFound.
	CreateAgentGrantForUser(ctx context.Context, ownerID int64, label, client, tokenHash string) (*AgentGrant, error)
	ListAgentGrants(ctx context.Context, ownerID int64) ([]AgentGrant, error)
	DeleteAgentGrant(ctx context.Context, ownerID int64, grantID string) error
	ResolveAgentGrant(ctx context.Context, tokenHash string) (*AgentGrant, error)
}

// LifecycleStore manages the lifetime of the instance store.
type LifecycleStore interface {
	// Lifecycle
	Close() error
}

// IdentityStore manages instance identities and sessions resolved by identity or token.
type IdentityStore interface {
	// --- Identity and sessions (av-30rj) -------------------------------
	// The identity provider is a login-time concern only: it is exchanged
	// once, at the callback, for a session row here. Everything below is
	// ours and identical whichever provider issued the identity, which is
	// what keeps a provider swap confined to one constructor. Types live in
	// users.go, the SQLite implementation in sqlite_users.go.

	// UpsertUser returns the user for a provider identity, creating the row
	// just-in-time on first login and refreshing the stored email on every
	// later one. The returned ID is the integer the rest of the schema
	// already calls owner_id.
	UpsertUser(ctx context.Context, externalID, email string) (*User, error)
	UpsertHostedUser(ctx context.Context, externalID, email string, sessionCreatedAt int64) (*User, error)
	DeleteHostedAccount(ctx context.Context, userID int64, sessionCutoff int64) ([]string, error)
	PendingHostedIdentityDeletions(context.Context) ([]string, error)
	CompleteHostedIdentityDeletion(context.Context, string) error
	SetHostedUserAdmin(ctx context.Context, userID int64, admin bool) error
	SetHostedUserDisabled(ctx context.Context, userID int64, disabled bool) error
	GetUser(ctx context.Context, id int64) (*User, error)
	// GetUserByExternalID is the same row reached by the key a *person* is
	// known by — a provider subject, or `local:<name>` — for callers holding
	// a name rather than an owner id. Unlike LookupLocalCredential below, it
	// does not treat "has no password" as "does not exist".
	GetUserByExternalID(ctx context.Context, externalID string) (*User, error)
	// GetUserByEmail is the fallback half of naming a recipient (av-6xjd).
	// A typed handle resolves as `local:<normalized>` first, through the
	// accessor above, because for an account this instance issued the login
	// name *is* the identity and external_id's UNIQUE constraint makes that
	// lookup exact. An OIDC row has no such name — its external_id is the
	// provider's subject — so email is what is left to address it by.
	//
	// Unlike external_id, email is not unique, so this refuses ambiguity
	// rather than resolving it: ErrAmbiguousUser when several accounts carry
	// the address, since picking one would mean granting a stranger access to
	// somebody's artifact on a coin flip. An empty email matches nothing —
	// the column is NOT NULL DEFAULT '' (migration 013) and a blank one is an
	// absent value, not a handle every such account answers to.
	GetUserByEmail(ctx context.Context, email string) (*User, error)

	// CreateSession records a logged-in browser under a caller-supplied
	// opaque id. GetSession returns ErrNotFound when that id is unknown *or*
	// expired — a revoked session and a lapsed one are the same answer to
	// the only question a caller asks. DeleteSession is the revocation, and
	// is idempotent. DeleteExpiredSessions is a janitor; nothing depends on
	// it having run.
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, id string) (*Session, error)
	DeleteSession(ctx context.Context, id string) error
	DeleteExpiredSessions(ctx context.Context) (int64, error)
}

// CredentialStore manages local credentials resolved by account identity.
type CredentialStore interface {
	// --- Local credentials (av-rzvf) -----------------------------------
	// A local account is a users row above with password_hash filled in, so
	// these methods read and write the same rows in the same owner_id space
	// as an OIDC identity — they are not a second directory. externalID is
	// auth.LocalExternalID(name); the hash is bcrypt, produced and compared
	// by internal/auth and only ever stored here.

	// LookupLocalCredential returns an account and its stored hash, or
	// ErrNotFound when the name is unknown *or* the account has no password.
	LookupLocalCredential(ctx context.Context, externalID string) (*User, string, error)
	// CreateLocalUser provisions an account, ErrDuplicateName if the name is
	// taken. SetLocalPassword changes one, or removes it when hash is empty.
	CreateLocalUser(ctx context.Context, u NewLocalUser) (*User, error)
	SetLocalPassword(ctx context.Context, userID int64, passwordHash string) error
	// CountLocalCredentials answers "does this instance have a login of its
	// own?"; ListUsers is the instance's user directory, oldest first.
	CountLocalCredentials(ctx context.Context) (int64, error)
	ListUsers(ctx context.Context) ([]*User, error)
}

// AdminStore manages instance-wide administrative account operations.
type AdminStore interface {
	// --- Administration (av-utap) --------------------------------------
	// An admin acting on the *instance*, as distinct from a person acting on
	// their own account (av-g2dx). Both refuse with ErrLastAdmin rather than
	// leave the instance with no enabled admin, and both answer ErrNotFound
	// for an id that does not exist.

	// SetUserAdmin promotes (unguarded) or demotes (guarded) an account.
	SetUserAdmin(ctx context.Context, userID int64, admin bool) error
	// SetUserDisabled stops an account signing in — and, when disabling,
	// deletes that user's sessions in the same transaction. Revoking the
	// live sessions is part of the operation rather than a courtesy the
	// caller adds: a disable a logged-in browser survives is not a disable.
	SetUserDisabled(ctx context.Context, userID int64, disabled bool) error
}

// EntitlementStore manages per-owner entitlements under instance administration.
type EntitlementStore interface {
	// --- Per-owner entitlements (av-2p8z) ------------------------------
	// What an owner is allowed, stored on their users row and read back with
	// it (User.Entitlement). Only an admin sets these — an entitlement a
	// person can raise on themselves is not a limit — which is why they are
	// here, in the block of methods that act on somebody else's account, and
	// not in the block below it.
	//
	// Nothing in this interface resolves an entitlement or refuses anything
	// because of one. "What is this owner allowed" needs the instance's
	// configured default as well as these rows, so it is one function in
	// package api and gates ask that rather than reading these columns.

	// SetEntitlement applies a partial change to one account's entitlement:
	// an unset field in the patch is left alone, and a patch that clears the
	// storage limit puts the account back on the instance default.
	// ErrInvalidEntitlement for a limit that is not one; ErrNotFound for an
	// account that does not exist.
	SetEntitlement(ctx context.Context, userID int64, p EntitlementPatch) error
	// ListEntitlementOverrides returns every account carrying an entitlement
	// of its own — the drift surface. An entitlement an external system
	// maintains can fall out of step with that system's view of reality, and
	// a discrepancy nobody can list is one nobody can find.
	ListEntitlementOverrides(ctx context.Context) ([]*User, error)
}

// AccountStore manages account operations scoped to the authenticated user.
type AccountStore interface {
	// --- A person's own account (av-4wyq, epic av-g2dx) -----------------
	// The two above are an admin acting on somebody else. These two are an
	// account acting on itself, and neither takes an id a request could
	// supply — the caller passes the owner its own session already resolved.

	// GetAccountSummary counts what deleting the account would destroy, so
	// the confirmation can state it rather than gesture at it. Shares are
	// counted because they are the consequence that lands on somebody else
	// (see the type).
	GetAccountSummary(ctx context.Context, userID int64) (AccountSummary, error)
	// DeleteAccount erases the account and everything it owns, returning the
	// blob ids it queued for deletion — collected and enqueued inside the same
	// transaction, because after it commits nothing can name them again.
	// ErrLastAdmin when the account is the instance's only enabled admin;
	// ErrNotFound when there is no such account. sqlite_account.go says what
	// it deletes and what the schema's cascades delete for it.
	DeleteAccount(ctx context.Context, userID int64) ([]string, error)
}

// ValidShareAttribution validates the owner-controlled anonymous-share branding policy.
func ValidShareAttribution(v string) bool { return v == "inherit" || v == "show" || v == "hide" }

// ShowShareAttribution gives an explicit owner choice precedence over the instance default.
func (a *Artifact) ShowShareAttribution(instance bool) bool {
	switch a.ShareAttribution {
	case "show":
		return true
	case "hide":
		return false
	default:
		return instance
	}
}
