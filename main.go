// The Write Path -- reproducible B-tree vs LSM micro-benchmark.
//
// Runs an IDENTICAL workload through two production embedded engines:
//   * Pebble  -- the LSM-tree storage engine behind CockroachDB.
//   * bbolt   -- the B+tree storage engine behind etcd.
//
// Same language, same key/value sizes, same operation counts, same batch
// and durability policy per phase -- so the only variable is the data
// structure. We measure: fill throughput (durable, fsync per batch),
// random-read throughput, mixed throughput, on-disk size (space
// amplification), and bytes written to the block layer via
// /proc/self/io (a uniform write-amplification proxy for both engines).
//
// Compression is disabled in Pebble so the comparison is structural
// (bbolt has no compression). Numbers depend on hardware, scale, and
// config; the harness is the artifact -- run it on your own machine.
package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/pebble"
	bolt "go.etcd.io/bbolt"
)

type Result struct {
	Engine         string  `json:"engine"`
	NumKeys        int     `json:"num_keys"`
	ValueSize      int     `json:"value_size"`
	BatchSize      int     `json:"batch_size"`
	FillOpsSec     float64 `json:"fill_ops_sec"`
	ReadOpsSec     float64 `json:"read_ops_sec"`
	MixedOpsSec    float64 `json:"mixed_ops_sec"`
	LogicalBytes   int64   `json:"logical_bytes"`
	DiskBytes      int64   `json:"disk_bytes_on_disk"`
	WriteBytesFill int64   `json:"device_write_bytes_fill"`
	WriteAmp       float64 `json:"write_amplification"`
	SpaceAmp       float64 `json:"space_amplification"`
}

func procWriteBytes() int64 {
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "write_bytes:") {
			fields := strings.Fields(line)
			if len(fields) == 2 {
				v, _ := strconv.ParseInt(fields[1], 10, 64)
				return v
			}
		}
	}
	return -1
}

func dirSize(path string) int64 {
	var size int64
	filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size
}

func keyFor(i uint64, buf []byte) {
	binary.BigEndian.PutUint64(buf[0:8], i)
	binary.BigEndian.PutUint64(buf[8:16], i*2654435761)
}

func main() {
	engine := flag.String("engine", "pebble", "pebble | bolt")
	n := flag.Int("n", 1000000, "number of keys")
	valSize := flag.Int("valsize", 100, "value size in bytes")
	batch := flag.Int("batch", 1000, "writes committed (and fsynced) per batch")
	readFrac := flag.Float64("readfrac", 0.5, "fraction of reads in mixed phase")
	seed := flag.Int64("seed", 42, "RNG seed (reproducibility)")
	dir := flag.String("dir", "/data/db", "data directory")
	flag.Parse()

	os.RemoveAll(*dir)
	os.MkdirAll(filepath.Dir(*dir), 0755)

	rng := rand.New(rand.NewSource(*seed))
	// Random insertion order over a dense key space.
	perm := rng.Perm(*n)
	value := make([]byte, *valSize)
	rng.Read(value)

	res := Result{
		Engine: *engine, NumKeys: *n, ValueSize: *valSize, BatchSize: *batch,
		LogicalBytes: int64(*n) * int64(16+*valSize),
	}

	switch *engine {
	case "pebble":
		runPebble(*dir, *n, *batch, *readFrac, perm, value, rng, &res)
	case "bolt":
		runBolt(*dir, *n, *batch, *readFrac, perm, value, rng, &res)
	default:
		fmt.Fprintln(os.Stderr, "unknown engine:", *engine)
		os.Exit(1)
	}

	res.DiskBytes = dirSize(*dir)
	if res.WriteBytesFill > 0 {
		res.WriteAmp = float64(res.WriteBytesFill) / float64(res.LogicalBytes)
	}
	if res.DiskBytes > 0 {
		res.SpaceAmp = float64(res.DiskBytes) / float64(res.LogicalBytes)
	}
	out, _ := json.Marshal(res)
	fmt.Println(string(out))
}

func runPebble(dir string, n, batch int, readFrac float64, perm []int, value []byte, rng *rand.Rand, res *Result) {
	opts := &pebble.Options{}
	opts.EnsureDefaults()
	opts.MemTableSize = 64 << 20 // 64 MiB, matching the RocksDB default discussed in the book
	for i := range opts.Levels {
		opts.Levels[i].Compression = pebble.NoCompression
	}
	db, err := pebble.Open(dir, opts)
	if err != nil {
		panic(err)
	}

	key := make([]byte, 16)
	// ---- FILL (durable: fsync per batch) ----
	w0 := procWriteBytes()
	t0 := time.Now()
	b := db.NewBatch()
	cnt := 0
	for _, idx := range perm {
		keyFor(uint64(idx), key)
		b.Set(key, value, nil)
		cnt++
		if cnt%batch == 0 {
			db.Apply(b, pebble.Sync)
			b.Close()
			b = db.NewBatch()
		}
	}
	if b.Count() > 0 {
		db.Apply(b, pebble.Sync)
	}
	b.Close()
	db.Flush()
	res.FillOpsSec = float64(n) / time.Since(t0).Seconds()
	w1 := procWriteBytes()
	if w0 >= 0 && w1 >= 0 {
		res.WriteBytesFill = w1 - w0
	}

	// ---- READ (random point lookups) ----
	t0 = time.Now()
	for i := 0; i < n; i++ {
		keyFor(uint64(rng.Intn(n)), key)
		v, closer, err := db.Get(key)
		if err == nil {
			_ = v
			closer.Close()
		}
	}
	res.ReadOpsSec = float64(n) / time.Since(t0).Seconds()

	// ---- MIXED (single ops, no fsync, same policy both engines) ----
	t0 = time.Now()
	for i := 0; i < n; i++ {
		keyFor(uint64(rng.Intn(n)), key)
		if rng.Float64() < readFrac {
			v, closer, err := db.Get(key)
			if err == nil {
				_ = v
				closer.Close()
			}
		} else {
			db.Set(key, value, pebble.NoSync)
		}
	}
	res.MixedOpsSec = float64(n) / time.Since(t0).Seconds()
	db.Close()
}

func runBolt(dir string, n, batch int, readFrac float64, perm []int, value []byte, rng *rand.Rand, res *Result) {
	os.MkdirAll(dir, 0755)
	path := filepath.Join(dir, "bolt.db")
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		panic(err)
	}
	bucket := []byte("d")

	key := make([]byte, 16)
	// ---- FILL (durable: fsync per batch, same batch size as Pebble) ----
	w0 := procWriteBytes()
	t0 := time.Now()
	i := 0
	for i < n {
		err := db.Update(func(tx *bolt.Tx) error {
			bk, e := tx.CreateBucketIfNotExists(bucket)
			if e != nil {
				return e
			}
			end := i + batch
			if end > n {
				end = n
			}
			for ; i < end; i++ {
				keyFor(uint64(perm[i]), key)
				if e := bk.Put(append([]byte{}, key...), value); e != nil {
					return e
				}
			}
			return nil
		})
		if err != nil {
			panic(err)
		}
	}
	res.FillOpsSec = float64(n) / time.Since(t0).Seconds()
	w1 := procWriteBytes()
	if w0 >= 0 && w1 >= 0 {
		res.WriteBytesFill = w1 - w0
	}

	// ---- READ (random point lookups) ----
	t0 = time.Now()
	db.View(func(tx *bolt.Tx) error {
		bk := tx.Bucket(bucket)
		for j := 0; j < n; j++ {
			keyFor(uint64(rng.Intn(n)), key)
			_ = bk.Get(key)
		}
		return nil
	})
	res.ReadOpsSec = float64(n) / time.Since(t0).Seconds()

	// ---- MIXED (single ops, no fsync, same policy both engines) ----
	db.NoSync = true
	t0 = time.Now()
	for j := 0; j < n; j++ {
		if rng.Float64() < readFrac {
			db.View(func(tx *bolt.Tx) error {
				keyFor(uint64(rng.Intn(n)), key)
				_ = tx.Bucket(bucket).Get(key)
				return nil
			})
		} else {
			db.Update(func(tx *bolt.Tx) error {
				keyFor(uint64(rng.Intn(n)), key)
				return tx.Bucket(bucket).Put(append([]byte{}, key...), value)
			})
		}
	}
	res.MixedOpsSec = float64(n) / time.Since(t0).Seconds()
	db.Close()
}
