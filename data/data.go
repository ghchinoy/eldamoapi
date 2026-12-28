package data

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
)

// The go:generate directive automates regenerating eldamo.jsonl.gz and manifest.json
// from Paul Strack's upstream eldamo-data.xml (preserving structured <element> and
// <ref><deriv> edges as well as the Declarative Precursor Shield).
//
//go:generate go run ../cmd/eldamo-build-bundle -xml ../../eldamo-app/data/eldamo-data.xml -gz eldamo.jsonl.gz -manifest manifest.json

// EldamoJSONLGz contains the gzipped, preprocessed JSON Lines dataset embedded directly into the Go binary.
// Embedding the compressed version (~4.5MB) instead of the raw JSONL (~24MB) keeps the Git footprint minimal,
// makes the repository 100% self-contained for serverless deployments (CI/CD), and avoids repository bloat.
//
//go:embed eldamo.jsonl.gz
var EldamoJSONLGz []byte

// ManifestJSON holds the embedded provenance metadata for EldamoJSONLGz.
//
//go:embed manifest.json
var ManifestJSON []byte

// Manifest describes the upstream Eldamo release and integrity metadata for the
// embedded eldamo.jsonl.gz dataset.
type Manifest struct {
	EldamoVersion string `json:"eldamo_version"`
	SourceRepo    string `json:"source_repo"`
	SourceTag     string `json:"source_tag"`
	SourceCommit  string `json:"source_commit"`
	WordCount     int    `json:"word_count"`
	BundleSHA256  string `json:"bundle_sha256"`
	GeneratedAt   string `json:"generated_at"`
}

// GetJSONL decompresses the embedded gzipped dataset and returns the raw JSONL bytes in-memory.
// This decompression executes in less than 20ms and requires negligible overhead on startup.
func GetJSONL() ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(EldamoJSONLGz))
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = reader.Close()
	}()

	return io.ReadAll(reader)
}

// GetManifest decodes the embedded dataset provenance manifest.
func GetManifest() (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(ManifestJSON, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// BundleSHA256 computes the lowercase hex SHA-256 digest of the embedded EldamoJSONLGz bytes.
func BundleSHA256() string {
	sum := sha256.Sum256(EldamoJSONLGz)
	return hex.EncodeToString(sum[:])
}
