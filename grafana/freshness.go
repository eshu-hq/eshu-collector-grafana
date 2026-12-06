// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash"
	"slices"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector"
)

const (
	freshnessHintPrefix = "grafana_observed_metadata:"
	freshnessHashDomain = "eshu.grafana.observed_metadata.freshness.v1"
)

type freshnessDigestEntry struct {
	kind             string
	schemaVersion    string
	stableKey        string
	sourceConfidence string
	tombstone        bool
	sourceSystem     string
	scopeID          string
	uri              string
	recordID         string
	payload          []byte
}

// contentFreshnessHint derives a deterministic SHA-256 content digest over the
// sorted emitted facts, excluding per-run generation identifiers and wall-clock
// observation timestamps so identical Grafana state yields the same hint across
// runs regardless of provider response order.
func contentFreshnessHint(facts []collector.Fact) (string, error) {
	entries := make([]freshnessDigestEntry, len(facts))
	for i, fact := range facts {
		payload, err := canonicalFreshnessPayload(fact.Payload)
		if err != nil {
			return "", err
		}
		entries[i] = freshnessDigestEntry{
			kind:             fact.Kind,
			schemaVersion:    fact.SchemaVersion,
			stableKey:        generationIndependentStableKey(fact),
			sourceConfidence: string(fact.SourceConfidence),
			tombstone:        fact.Tombstone,
			sourceSystem:     fact.SourceRef.SourceSystem,
			scopeID:          fact.SourceRef.ScopeID,
			uri:              fact.SourceRef.URI,
			recordID:         fact.SourceRef.RecordID,
			payload:          payload,
		}
	}
	slices.SortFunc(entries, compareFreshnessDigestEntry)

	hasher := sha256.New()
	writeLengthPrefixedString(hasher, freshnessHashDomain)
	var countBuf [8]byte
	binary.BigEndian.PutUint64(countBuf[:], uint64(len(entries)))
	_, _ = hasher.Write(countBuf[:])
	for _, entry := range entries {
		writeLengthPrefixedString(hasher, entry.kind)
		writeLengthPrefixedString(hasher, entry.schemaVersion)
		writeLengthPrefixedString(hasher, entry.stableKey)
		writeLengthPrefixedString(hasher, entry.sourceConfidence)
		if entry.tombstone {
			_, _ = hasher.Write([]byte{1})
		} else {
			_, _ = hasher.Write([]byte{0})
		}
		writeLengthPrefixedString(hasher, entry.sourceSystem)
		writeLengthPrefixedString(hasher, entry.scopeID)
		writeLengthPrefixedString(hasher, entry.uri)
		writeLengthPrefixedString(hasher, entry.recordID)
		writeLengthPrefixedBytes(hasher, entry.payload)
	}
	return freshnessHintPrefix + hex.EncodeToString(hasher.Sum(nil)), nil
}

func generationIndependentStableKey(fact collector.Fact) string {
	genID := strings.TrimSpace(fact.SourceRef.GenerationID)
	if genID == "" {
		return fact.StableKey
	}
	prefix := fact.Kind + ":" + genID + ":"
	if rest, ok := strings.CutPrefix(fact.StableKey, prefix); ok {
		return fact.Kind + ":" + rest
	}
	return fact.StableKey
}

func canonicalFreshnessPayload(payload map[string]any) ([]byte, error) {
	if len(payload) == 0 {
		return []byte("{}"), nil
	}
	filtered := make(map[string]any, len(payload))
	for key, value := range payload {
		if key == "observed_at" || key == "generation_id" {
			continue
		}
		filtered[key] = value
	}
	return json.Marshal(filtered)
}

func compareFreshnessDigestEntry(a, b freshnessDigestEntry) int {
	if c := cmp.Or(
		cmp.Compare(a.kind, b.kind),
		cmp.Compare(a.schemaVersion, b.schemaVersion),
		cmp.Compare(a.stableKey, b.stableKey),
		cmp.Compare(a.sourceConfidence, b.sourceConfidence),
		compareBool(a.tombstone, b.tombstone),
		cmp.Compare(a.sourceSystem, b.sourceSystem),
		cmp.Compare(a.scopeID, b.scopeID),
		cmp.Compare(a.uri, b.uri),
		cmp.Compare(a.recordID, b.recordID),
	); c != 0 {
		return c
	}
	return bytes.Compare(a.payload, b.payload)
}

func compareBool(a, b bool) int {
	if a == b {
		return 0
	}
	if !a {
		return -1
	}
	return 1
}

func writeLengthPrefixedBytes(hasher hash.Hash, value []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = hasher.Write(length[:])
	_, _ = hasher.Write(value)
}

func writeLengthPrefixedString(hasher hash.Hash, value string) {
	writeLengthPrefixedBytes(hasher, []byte(value))
}
