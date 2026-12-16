package api

import (
	"context"
	"testing"
	"time"
)

func TestConnectionCacheMaintenanceRunsWithConnectorsDisabled(t *testing.T) {
	pruned := make(chan time.Time, 1)
	ro := NewRouter(Config{Store: &recordingConnectionCachePruner{pruned: pruned}})
	if ro.stores.connections != nil || ro.stores.pendingConnections != nil || ro.stores.vendorUsage != nil || ro.stores.relay != nil {
		t.Fatal("a cache pruner alone must not enable other optional capabilities")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ro.StartConnectorMaintenance(ctx)
	select {
	case <-pruned:
	case <-time.After(5 * time.Second):
		t.Fatal("startup must prune cached provider data even with connectors disabled")
	}
}

type recordingConnectionCachePruner struct {
	Store
	pruned chan time.Time
}

func (s *recordingConnectionCachePruner) PruneConnectionCache(ctx context.Context, now time.Time) error {
	select {
	case s.pruned <- now:
	case <-ctx.Done():
	}
	return nil
}
