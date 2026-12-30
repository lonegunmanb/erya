package server

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lonegunmanb/erya/internal/actorhost"
	"github.com/lonegunmanb/erya/internal/collab"
)

func TestQCReproClosedServersReleaseProjection(t *testing.T) {
	probe, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()

	keys := make([]string, 0, 4)
	clusters := make([]*actorhost.MemCluster, 0, 4)
	for range 4 {
		func() {
			cluster, err := actorhost.NewMemCluster("user:admin")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cluster.Close() }()
			invoker := cluster.Invoker()
			store, err := collab.OpenSQLiteStore(t.Context(), filepath.Join(t.TempDir(), "collab.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			srv, err := NewServer(invoker, Options{EphemeralBackend: true, CollabStore: store})
			if err != nil {
				t.Fatal(err)
			}
			srv.Close()
			if wikiStoreForClient(srv.client) != nil {
				t.Fatal("closed server client still retained in wikiStoresByClient")
			}
			key, ok := actorInvokerKey(invoker)
			if !ok {
				t.Fatal("missing backend key")
			}
			keys = append(keys, "invoker:"+key)
			clusters = append(clusters, cluster)
		}()
	}
	clusters = nil
	runtime.GC()
	runtime.GC()

	projection := observationProjectionForInvoker(probe.Invoker())
	sharedProjectionRegistry.mu.Lock()
	for _, key := range keys {
		if _, exists := sharedProjectionRegistry.byKey[key]; exists {
			sharedProjectionRegistry.mu.Unlock()
			t.Fatal("closed server projection retained after collection and pruning")
		}
	}
	sharedProjectionRegistry.mu.Unlock()
	runtime.KeepAlive(projection)

	// Active server control: wikiStoreForClient still resolves while server is open.
	activeCluster, err := actorhost.NewMemCluster("user:admin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = activeCluster.Close() }()
	activeStore, err := collab.OpenSQLiteStore(t.Context(), filepath.Join(t.TempDir(), "active.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = activeStore.Close() }()
	activeSrv, err := NewServer(activeCluster.Invoker(), Options{EphemeralBackend: true, CollabStore: activeStore})
	if err != nil {
		t.Fatal(err)
	}
	defer activeSrv.Close()
	if wikiStoreForClient(activeSrv.client) == nil {
		t.Fatal("active server client failed to resolve wiki store")
	}
}
