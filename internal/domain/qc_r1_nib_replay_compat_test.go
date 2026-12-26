package domain

import (
	"encoding/json"
	"testing"
)

func TestQCReproNibReplayWireCompatibility(t *testing.T) {
	// Captured from pre-change buildNibReplayDescriptor for a zero-arity approved() fact.
	const wire = `{"manifest":{"scope_mode":"","viewer_space":"","expand_hops":0,"catalog_epoch":0,"space_epochs":null,"budget":{},"coverage_status":"","input_digest":"","complete":false},"request":{"mode":"","viewer_space_path":"","budget":{}},"input_ref":"erya://nib/replay/ef14e4e79e3b1d569d7b991bc8fa26e321a6a42328aa3a45a533168e0577c022","replay":{"replay_id":"ef14e4e79e3b1d569d7b991bc8fa26e321a6a42328aa3a45a533168e0577c022","input_ref":"erya://nib/replay/ef14e4e79e3b1d569d7b991bc8fa26e321a6a42328aa3a45a533168e0577c022","request":{"mode":"","viewer_space_path":"","budget":{}},"catalog_epoch":0,"input_digest":"","complete":false,"captured_input":{"request":{"mode":"","viewer_space_path":"","budget":{}},"manifest":{"scope_mode":"","viewer_space":"","expand_hops":0,"catalog_epoch":0,"space_epochs":null,"budget":{},"coverage_status":"","input_digest":"","complete":false},"facts":[{"predicate":"approved","args":[],"polarity":"POSITIVE","namespaced_roots":["/policy#obs-1"],"origin_space_path":"/policy","claim_id":"claim-1"}],"ontology":{},"content_digest":"51a2dfb25068f0895e0276ea54b2b69cee5c0023bb8794f762fbe617f565b783"}}}`
	var payload NibHandoffPayload
	if err := json.Unmarshal([]byte(wire), &payload); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveNibHandoffInput(payload)
	if err != nil {
		t.Fatalf("previously valid queued handoff no longer resolves: %v", err)
	}
	if len(got.Facts) != 1 || got.Facts[0].Predicate != "approved" {
		t.Fatalf("wrong replay facts: %+v", got.Facts)
	}

	// Tampered content digest must still fail strictly.
	tampered := payload
	tampered.Replay.CapturedInput.ContentDigest = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := ResolveNibHandoffInput(tampered); err == nil {
		t.Fatal("expected tampered nib handoff digest to be rejected")
	}
}
