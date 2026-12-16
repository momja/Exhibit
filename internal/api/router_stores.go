package api

import (
	"context"
	"time"

	"github.com/momja/Exhibit/internal/store"
)

// Each handler names the subsystem it uses. The field types limit which
// operations are available even when SQLite backs all of them.
type routerStores struct {
	artifacts    store.ArtifactStore
	versions     store.VersionStore
	assets       store.AssetStore
	blobQueue    store.BlobQueueStore
	storage      store.StorageAccountingStore
	origins      store.OriginStore
	collections  store.CollectionStore
	tags         store.TagStore
	state        store.StateStore
	agent        store.AgentStore
	inference    store.InferenceStore
	shares       store.ShareStore
	agentGrants  store.AgentGrantStore
	identities   store.IdentityStore
	credentials  store.CredentialStore
	admin        store.AdminStore
	entitlements store.EntitlementStore
	accounts     store.AccountStore
	mobile       store.MobileStore
	home         store.HomeStore

	// Optional capabilities are independent. A wrapper may provide only some.
	relay              store.RelayStore
	vendorUsage        vendorUsageStore
	connectionCache    connectionCachePruner
	pendingConnections pendingConnectionReader
	connections        connectionReader
}

type connectionCachePruner interface {
	PruneConnectionCache(context.Context, time.Time) error
}

type pendingConnectionReader interface {
	ListPendingVendorConnections(context.Context, int64, time.Time) ([]store.PendingVendorConnection, error)
}

type connectionReader interface {
	ListConnections(context.Context, int64) ([]*store.ConnectionRecord, error)
}

func newRouterStores(st Store) routerStores {
	stores := routerStores{
		artifacts:    st,
		versions:     st,
		assets:       st,
		blobQueue:    st,
		storage:      st,
		origins:      st,
		collections:  st,
		tags:         st,
		state:        st,
		agent:        st,
		inference:    st,
		shares:       st,
		agentGrants:  st,
		identities:   st,
		credentials:  st,
		admin:        st,
		entitlements: st,
		accounts:     st,
		mobile:       st,
		home:         st,
	}
	stores.relay, _ = st.(store.RelayStore)
	stores.vendorUsage, _ = st.(vendorUsageStore)
	stores.connectionCache, _ = st.(connectionCachePruner)
	stores.pendingConnections, _ = st.(pendingConnectionReader)
	stores.connections, _ = st.(connectionReader)
	return stores
}
