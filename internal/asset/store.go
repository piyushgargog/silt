// Package asset provides bounded, verified writes for Silt's large file stores.
package asset

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const Limit int64 = 2 << 30

var ErrInvalid = errors.New("large file exceeds 2 GiB or fails SHA-256 verification")

func Valid(hash string) bool {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// Store publishes only complete objects. An empty expected hash is for local ingestion.
func Store(dir, expected string, src io.Reader) (string, int64, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", 0, err
	}
	f, err := os.CreateTemp(dir, ".transfer-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(f.Name())
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(src, Limit+1))
	sum := hex.EncodeToString(hash.Sum(nil))
	if err == nil && (size > Limit || expected != "" && expected != sum) {
		err = ErrInvalid
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", 0, err
	}
	err = os.Rename(f.Name(), filepath.Join(dir, sum))
	return sum, size, err
}
