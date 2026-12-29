package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
)

// readRawFloat32Stream reads a simple little-endian float32 stream:
//
//	[uint32 count][uint32 dims] followed by count * ([uint64 page_id][dims * float32])
//
// and intersects it with validIDs (Candir's embedded top-level page IDs).
func readRawFloat32Stream(r io.Reader, validIDs map[uint64]bool) ([]uint64, []float32, int, error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, nil, 0, fmt.Errorf("read raw header: %w", err)
	}
	count := int(binary.LittleEndian.Uint32(header[0:4]))
	dims := int(binary.LittleEndian.Uint32(header[4:8]))
	if count <= 0 || dims <= 0 {
		return nil, nil, 0, fmt.Errorf("invalid raw header count=%d dims=%d", count, dims)
	}

	rowBuf := make([]byte, 8+dims*4)
	ids := make([]uint64, 0, min(count, len(validIDs)))
	vecs := make([]float32, 0, min(count, len(validIDs))*dims)

	for i := range count {
		if _, err := io.ReadFull(r, rowBuf); err != nil {
			return nil, nil, 0, fmt.Errorf("read row %d: %w", i, err)
		}
		pid := binary.LittleEndian.Uint64(rowBuf[0:8])
		if len(validIDs) > 0 && !validIDs[pid] {
			continue
		}
		ids = append(ids, pid)
		off := 8
		for range dims {
			vecs = append(vecs, math.Float32frombits(binary.LittleEndian.Uint32(rowBuf[off:off+4])))
			off += 4
		}
	}
	return ids, vecs, dims, nil
}

func main() {
	inPath := flag.String("in", "-", "Input raw float32 stream file (or '-' for stdin)")
	outPath := flag.String("out", "data/eldamo-vectors.bin.gz", "Output gzipped ELDV v1 sidecar path")
	shaPath := flag.String("sha-out", "", "Optional path to write lowercase hex SHA-256 digest")
	model := flag.String("model", "gemini-embedding-2", "Canonical embedding_model recorded in ELDV header")
	quantName := flag.String("quant", "int8", "Quantization mode: int8 (default) or float32")
	flag.Parse()

	quant := index.QuantInt8
	switch *quantName {
	case "int8":
		quant = index.QuantInt8
	case "float32":
		quant = index.QuantFloat32
	default:
		log.Fatalf("unsupported -quant %q (expected int8 or float32)", *quantName)
	}

	manifest, err := data.GetManifest()
	if err != nil {
		log.Fatalf("load embedded manifest: %v", err)
	}
	rawLex, err := data.GetJSONL()
	if err != nil {
		log.Fatalf("load embedded lexicon: %v", err)
	}
	lexIdx, err := index.NewIndex(rawLex)
	if err != nil {
		log.Fatalf("build lexicon index: %v", err)
	}
	validIDs := make(map[uint64]bool, len(lexIdx.Words))
	for idStr := range lexIdx.Words {
		var pid uint64
		if _, err := fmt.Sscanf(idStr, "%d", &pid); err == nil {
			validIDs[pid] = true
		}
	}

	var in io.Reader = os.Stdin
	if *inPath != "" && *inPath != "-" {
		f, err := os.Open(*inPath)
		if err != nil {
			log.Fatalf("open input %q: %v", *inPath, err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}

	ids, vecs, dims, err := readRawFloat32Stream(in, validIDs)
	if err != nil {
		log.Fatalf("read raw vectors: %v", err)
	}
	if len(ids) == 0 {
		log.Fatalf("0 vectors matched Candir's %d top-level entries", len(validIDs))
	}

	meta := index.VectorMeta{
		EldamoVersion:        manifest.EldamoVersion,
		DatasetSHA256:        manifest.BundleSHA256,
		EmbeddingModel:       *model,
		OutputDimensionality: dims,
	}

	var gzBuf bytes.Buffer
	if err := index.WriteVectorIndexGzip(&gzBuf, meta, quant, dims, ids, vecs); err != nil {
		log.Fatalf("write ELDV sidecar: %v", err)
	}
	if err := os.WriteFile(*outPath, gzBuf.Bytes(), 0o600); err != nil {
		log.Fatalf("write %q: %v", *outPath, err)
	}

	sum := sha256.Sum256(gzBuf.Bytes())
	shaHex := hex.EncodeToString(sum[:])
	if *shaPath != "" {
		if err := os.WriteFile(*shaPath, []byte(shaHex+"  "+*outPath+"\n"), 0o600); err != nil {
			log.Fatalf("write %q: %v", *shaPath, err)
		}
	}

	fmt.Printf("Exported %s (eldamo=%s, model=%s, dims=%d, quant=%s, matched=%d/%d, size=%d bytes, sha256=%s)\n",
		*outPath, manifest.EldamoVersion, *model, dims, *quantName, len(ids), len(validIDs), gzBuf.Len(), shaHex)
}
