package s3

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/storage"
)

func TestMoveRejectsMatchingObjectAcrossS3Identities(t *testing.T) {
	for _, test := range []struct {
		name, source, target string
		provider             Provider
		targetPrefix         string
	}{
		{name: "DNS and IP", source: "http://localhost:9000", target: "http://127.0.0.1:9000", provider: Compatible},
		{name: "AWS and compatible", source: "https://s3.us-east-1.amazonaws.com", target: "https://s3.us-east-1.amazonaws.com", provider: AWS},
		{name: "DNS and IP with a namespace", source: "http://localhost:9000", target: "http://127.0.0.1:9000", provider: Compatible, targetPrefix: "nested/"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, sourceBackend, gate, peer := conditionalWireEndpoint(t, test.provider, test.source)
			cfg := conditionalWireConfig(Compatible, test.target)
			cfg.HTTPClient = gate
			if test.targetPrefix != "" {
				cfg.Namespace, _ = storage.ParsePrefix(test.targetPrefix)
			}
			target, targetBackend := openConditionalDisk(t, "same-peer", cfg)
			sourceKey, _ := storage.ParseKey(test.targetPrefix + "only-copy")
			targetKey, _ := storage.ParseKey("only-copy")
			from, sourceErr := sourceBackend.Locate(sourceKey)
			to, targetErr := targetBackend.Locate(targetKey)
			if sourceErr != nil || targetErr != nil || from == to {
				t.Fatal("expected different configured identities", sourceErr, targetErr)
			}
			if _, err := conditionalPut(t.Context(), source, sourceKey, 16, 'a', storage.WriteCondition{}); err != nil {
				t.Fatal(err)
			}
			peer.mu.Lock()
			before := len(peer.requests)
			peer.mu.Unlock()
			result, err := source.MoveTo(t.Context(), sourceKey, target, targetKey, storage.CopyOptions{})
			if !errors.Is(err, storage.Invalid) || result.Destination.IsSet() || result.DestinationOutcome != storage.Unchanged || result.SourceOutcome != storage.Unchanged {
				t.Errorf("expected alias refusal before mutation, got %v, %v", result, err)
			}
			peer.mu.Lock()
			requests := slices.Clone(peer.requests[before:])
			peer.mu.Unlock()
			if len(requests) != 2 || requests[0].method != http.MethodHead || requests[1].method != http.MethodHead {
				t.Errorf("aliased move should only inspect source and destination, got %v", requests)
			}
			conditionalRead(t, source, sourceKey, 16, 'a')
		})
	}
}

func TestMoveRetriesAfterS3SourceDeleteFailure(t *testing.T) {
	source, _, _, sourcePeer := conditionalWireEndpoint(t, Compatible, "https://source.example.test")
	target, _, _, targetPeer := conditionalWireEndpoint(t, Compatible, "https://target.example.test")
	key, _ := storage.ParseKey("object")
	if _, err := conditionalPut(t.Context(), source, key, 16, 'a', storage.WriteCondition{}); err != nil {
		t.Fatal(err)
	}
	original, err := source.Stat(t.Context(), key, storage.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sourcePeer.mu.Lock()
	sourcePeer.denyDelete = true
	sourcePeer.mu.Unlock()
	targetPeer.mu.Lock()
	targetPeer.now = original.Modified.UTC().Add(time.Second)
	targetPeer.mu.Unlock()

	result, err := source.MoveTo(t.Context(), key, target, key, storage.CopyOptions{})
	if !errors.Is(err, storage.Forbidden) || !result.Destination.IsSet() || result.DestinationOutcome != storage.Applied || result.SourceOutcome != storage.Unchanged {
		t.Fatal("expected publication with a refused source delete", result, err)
	}
	conditionalRead(t, source, key, 16, 'a')
	copyInfo, err := target.Stat(t.Context(), key, storage.ReadOptions{})
	if err != nil || copyInfo.ETag != original.ETag || copyInfo.Size != original.Size || !copyInfo.Modified.UTC().After(original.Modified.UTC()) {
		t.Fatal("retry requires a matching validator and size with a later modification time", err)
	}
	sourcePeer.mu.Lock()
	sourcePeer.denyDelete = false
	sourcePeer.mu.Unlock()
	assertCompletedMove(t, source, target, key)
}

func TestMoveAllowsDifferentObjectsAcrossDistinctS3Stores(t *testing.T) {
	source, _, _, _ := conditionalWireEndpoint(t, Compatible, "https://source.example.test")
	target, _, _, _ := conditionalWireEndpoint(t, Compatible, "https://target.example.test")
	key, _ := storage.ParseKey("object")
	if _, err := conditionalPut(t.Context(), source, key, 16, 'a', storage.WriteCondition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := conditionalPut(t.Context(), target, key, 16, 'b', storage.WriteCondition{}); err != nil {
		t.Fatal(err)
	}
	assertCompletedMove(t, source, target, key)
}

func TestMoveSkipsDestinationInspectionForDistinctS3Objects(t *testing.T) {
	for _, test := range []struct {
		name, targetKey, targetBucket string
		separateDisk, retry, denyHead bool
	}{
		{name: "different key on one disk", targetKey: "target"},
		{name: "different key across configurations", targetKey: "target", separateDisk: true},
		{name: "retry with identical metadata", targetKey: "target", retry: true},
		{name: "destination metadata forbidden", targetKey: "target", denyHead: true},
		{name: "same key in different buckets", targetKey: "source", targetBucket: "other-bucket", separateDisk: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, backend, _, peer := conditionalWireEndpoint(t, Compatible, "https://source.example.test")
			// Disable optional publication verification to isolate the move's preflight.
			backend.config.VerifyPublication = false
			config := backend.config
			if test.targetBucket != "" {
				config.Bucket = test.targetBucket
			}
			target := source
			if test.separateDisk {
				config.Endpoint = "https://target.example.test"
				target, _ = openConditionalDisk(t, "target", config)
			}
			from, _ := storage.ParseKey("source")
			to, _ := storage.ParseKey(test.targetKey)
			if _, err := conditionalPut(t.Context(), source, from, 16, 'a', storage.WriteCondition{}); err != nil {
				t.Fatal(err)
			}
			if _, err := conditionalPut(t.Context(), target, to, 16, 'a', storage.WriteCondition{}); err != nil {
				t.Fatal(err)
			}
			original, err := source.Stat(t.Context(), from, storage.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			existing, err := target.Stat(t.Context(), to, storage.ReadOptions{})
			if err != nil || existing.ETag != original.ETag || existing.Size != original.Size || existing.Modified != original.Modified {
				t.Fatal("expected identical metadata for distinct objects", err)
			}
			targetPath := "/" + config.Bucket + "/" + to.String()
			if test.denyHead {
				peer.mu.Lock()
				peer.denyHead = targetPath
				peer.mu.Unlock()
				if _, err := target.Stat(t.Context(), to, storage.ReadOptions{}); !errors.Is(err, storage.Forbidden) {
					t.Fatal("expected the destination metadata request to be forbidden", err)
				}
			}
			peer.mu.Lock()
			before := len(peer.requests)
			peer.denyDelete = test.retry
			peer.mu.Unlock()
			result, err := source.MoveTo(t.Context(), from, target, to, storage.CopyOptions{})
			if test.retry {
				if !errors.Is(err, storage.Forbidden) || result.DestinationOutcome != storage.Applied || result.SourceOutcome != storage.Unchanged {
					t.Fatal("expected a published destination and a refused source delete", result, err)
				}
				peer.mu.Lock()
				peer.denyDelete = false
				peer.mu.Unlock()
				result, err = source.MoveTo(t.Context(), from, target, to, storage.CopyOptions{})
			}
			if err != nil || !result.Destination.IsSet() || result.DestinationOutcome != storage.Applied || result.SourceOutcome != storage.Applied {
				t.Fatal("expected the move to complete", result, err)
			}
			peer.mu.Lock()
			requests := slices.Clone(peer.requests[before:])
			peer.mu.Unlock()
			for _, request := range requests {
				if request.path == targetPath && request.method != http.MethodPut {
					t.Errorf("move made an unexpected destination request: %v", request)
				}
			}
			if _, err := source.Stat(t.Context(), from, storage.ReadOptions{}); !errors.Is(err, storage.NotFound) {
				t.Fatal("source must be absent after the move", err)
			}
			conditionalRead(t, target, to, 16, 'a')
		})
	}
}

func assertCompletedMove(t *testing.T, source, target *storage.Disk, key storage.ObjectKey) {
	t.Helper()
	result, err := source.MoveTo(t.Context(), key, target, key, storage.CopyOptions{})
	if err != nil || !result.Destination.IsSet() || result.DestinationOutcome != storage.Applied || result.SourceOutcome != storage.Applied {
		t.Fatal("expected a completed move", result, err)
	}
	if _, err := source.Stat(t.Context(), key, storage.ReadOptions{}); !errors.Is(err, storage.NotFound) {
		t.Fatal("source must be absent after the move", err)
	}
	conditionalRead(t, target, key, 16, 'a')
}
