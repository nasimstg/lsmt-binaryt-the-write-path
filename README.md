# The Write Path — LSM-tree vs B-tree benchmark harness

A small, reproducible benchmark that runs an **identical** workload through two
production embedded storage engines so that the only variable is the data
structure:

- **Pebble** — the LSM-tree engine behind CockroachDB.
- **bbolt** — the copy-on-write B+tree behind etcd.

Same key size, value size, operation counts, batch size, and per-phase
durability for both. Pebble compression is disabled so the comparison is purely
structural. It is the harness behind the book *The Write Path*
(https://www.nasimstg.dev).

## The finding

At 1,000,000 random keys (100-byte values) on an AMD Ryzen 7 5700X via Docker:

| Engine | Write (ops/s) | Read (ops/s) | Mixed (ops/s) | Write amp. | Space amp. |
|---|--:|--:|--:|--:|--:|
| Pebble (LSM)      | **319,942** | 66,205 | **119,458** | **2.5×** | 2.6× |
| bbolt (B+tree)    | 27,982 | **1,151,946** | 47,916 | 44× | **1.9×** |

The LSM takes writes ~11× faster; the B+tree reads ~17× faster. Note the write
amplification: in this **random-insert** regime the copy-on-write B+tree wrote
far more than the LSM — the opposite of the "LSM = high write amplification"
shorthand, which describes the *update-heavy-at-scale* regime instead. Write
amplification is regime-dependent.

## Run it

```bash
docker build -t writepath-bench .
docker run --rm writepath-bench -engine pebble -n 1000000 -valsize 100
docker run --rm writepath-bench -engine bolt   -n 1000000 -valsize 100
```

Flags: `-n` keys, `-valsize` value bytes, `-batch` writes per fsync'd batch,
`-readfrac` read share in the mixed phase, `-seed` RNG seed.

## What it measures

- **Fill** — random inserts, committed in batches with an fsync per batch (durable bulk load).
- **Read** — random point lookups.
- **Mixed** — single-op reads/writes at `-readfrac`, no per-op fsync (same policy for both engines).
- **Write amplification** — device `write_bytes` (from `/proc/self/io`) during fill ÷ logical bytes.
- **Space amplification** — on-disk size after fill ÷ logical bytes.

## Honest caveats

- A **desktop**, not a server with enterprise NVMe; storage is the Docker Desktop
  WSL2 virtual disk. Absolute numbers will differ on your hardware — re-run it.
- **Embedded engines** stand in for the RocksDB/PostgreSQL designs discussed in
  the book; running a full SQL server against an embedded KV store head-to-head
  would not be apples-to-apples.
- Numbers are taken right after a bulk load, before background compaction fully
  settles, so Pebble's space amplification is an upper bound for that moment.

## License

MIT for the harness code. Measurements are illustrative; reproduce on your own
system before making production decisions.
