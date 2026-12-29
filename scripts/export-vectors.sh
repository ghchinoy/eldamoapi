#!/usr/bin/env bash
set -euo pipefail

# Exports Candir's compact 768d int8 ELDV v1 vector sidecar (data/eldamo-vectors.bin.gz)
# directly from sister repo ~/projects/eldamo-app/dist/eldamo.db's packed SQLite BLOB chunks.
# Usage:
#   ./scripts/export-vectors.sh [path/to/eldamo.db] [output.bin.gz]

DB_PATH="${1:-../eldamo-app/dist/eldamo.db}"
OUT_PATH="${2:-data/eldamo-vectors.bin.gz}"
SHA_PATH="${OUT_PATH}.sha256"

if [ ! -f "$DB_PATH" ]; then
    echo "Error: Eldamo SQLite DB not found at $DB_PATH" >&2
    echo "Run 'make fetch-db' or 'make sync-db' in ../eldamo-app first." >&2
    exit 1
fi

python3 - "$DB_PATH" <<'PY' | go run ./cmd/eldamo-export-vectors -in - -out "$OUT_PATH" -sha-out "$SHA_PATH" -quant int8
import sqlite3, struct, sys

db_path = sys.argv[1]
con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
cur = con.cursor()

dims = int(cur.execute("SELECT value FROM meta WHERE key = 'embedding_dimensions'").fetchone()[0])
chunks = {cid: blob for cid, blob in cur.execute("SELECT rowid, vectors FROM word_vectors_vector_chunks00")}
rows = cur.execute("SELECT rowid, chunk_id, chunk_offset FROM word_vectors_rowids ORDER BY rowid").fetchall()

out = sys.stdout.buffer
out.write(struct.pack("<II", len(rows), dims))
stride = dims * 4
for rowid, chunk_id, chunk_offset in rows:
    blob = chunks[chunk_id]
    off = chunk_offset * stride
    out.write(struct.pack("<Q", rowid))
    out.write(blob[off:off + stride])
out.flush()
PY
