// Package store has shared bbolt helpers: key and value encoding and the meta
// bucket. The index and the crawler use it and share one database file.
package store

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"

	bolt "go.etcd.io/bbolt"
)

// BMeta is the service bucket: counters, settings, daemon state.
var BMeta = []byte("meta")

// Itob turns a numeric id into a key (big-endian, so keys sort as numbers).
func Itob(id int) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(id))
	return b
}

func GobEncode(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func GobDecode(data []byte, v any) error {
	return gob.NewDecoder(bytes.NewReader(data)).Decode(v)
}

func MetaGetU64(meta *bolt.Bucket, key string) uint64 {
	v := meta.Get([]byte(key))
	if len(v) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(v)
}

func MetaPutU64(meta *bolt.Bucket, key string, val uint64) error {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, val)
	return meta.Put([]byte(key), b)
}
