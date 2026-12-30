package server_test

import (
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

func BenchmarkOverlayBatchImport1000(b *testing.B) {
	// Five batches at the 1,000-item request limit: each of the 1,000
	// entities has a registration, Wiki, observation, mention and claim.
	const batches, perBatch = 5, 200
	var payloads [batches][]domain.OverlayItem
	for i := range payloads {
		payloads[i] = stage8ImportItems(i*perBatch, perBatch)
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		store, closeStore := stage8OpenStore(b, ":memory:")
		f := newStage8Fixture(b, server.Options{CollabStore: store})
		baseRev := f.warm(b)
		path := overlayAPIPath + "/" + f.create(b, adminHeaders()).OverlayID
		before := f.spy.counts()
		b.StartTimer()
		for _, items := range payloads {
			f.stage(b, path, items)
		}
		f.checkpoint(b, path, batches*perBatch*5)
		b.StopTimer()
		f.spy.check(b, "benchmark stage and checkpoint", before, stage8Calls{})
		// Validate Apply out of band so ns/op represents import and checkpoint.
		f.checkImportApply(b, path, baseRev, batches*perBatch)
		f.closeServer()
		f.closeCluster()
		closeStore()
		b.StartTimer()
	}
	b.ReportMetric(batches*perBatch, "entities/op")
}
