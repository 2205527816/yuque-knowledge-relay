package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

type confirmedWrite struct {
	Owner  int64
	Target string
	Draft  string
}

func writeDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func writeDestination(doc Document, lib Library, binding yuqueBinding, job writeJob) string {
	return writeDigest([]any{doc.ID, doc.OwnerID, doc.Title, doc.RawMD, doc.ContentHash, doc.SourceURL,
		doc.FormulaState, doc.Retention, lib.ID, lib.Namespace, lib.Slug, binding.id, binding.hash, job.force, job.anns})
}
