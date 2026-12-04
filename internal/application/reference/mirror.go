package reference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"findJobs/internal/ports"
)

// JSONStore is the public object store used by the reference mirror.
type JSONStore interface {
	// Hash returns the stored checksum, or an empty string if missing.
	Hash(ctx context.Context, key string) (string, error)
	PutJSON(ctx context.Context, key, hash, cacheControl string, data []byte) error
}

// Mirror copies the existing snapshots to a public bucket. Run it under the
// scheduler lock so an older run cannot replace a newer manifest.
type Mirror struct {
	assets ports.AssetRepository
	store  JSONStore
}

func NewMirror(assets ports.AssetRepository, store JSONStore) *Mirror {
	return &Mirror{assets: assets, store: store}
}

func (m *Mirror) Publish(ctx context.Context) error {
	manifest, err := m.assets.Manifest(ctx)
	if err != nil {
		return fmt.Errorf("read reference manifest: %w", err)
	}
	if len(manifest) == 0 {
		return nil // startup can run before the first snapshots have been generated
	}
	for _, kind := range slices.Sorted(maps.Keys(manifest)) {
		entry := manifest[kind]
		if !assetFile.MatchString(entry.File) || !strings.HasPrefix(entry.File, kind+"-") || entry.SHA256 == "" {
			return fmt.Errorf("invalid reference manifest entry for %q", kind)
		}
		hash, err := m.store.Hash(ctx, entry.File)
		if err != nil {
			return fmt.Errorf("check reference object %q: %w", entry.File, err)
		}
		if hash == entry.SHA256 {
			continue
		}
		asset, err := m.assets.Get(ctx, entry.File)
		if err != nil {
			return fmt.Errorf("read reference asset %q: %w", entry.File, err)
		}
		if checksum(asset.Content) != entry.SHA256 {
			return fmt.Errorf("checksum mismatch for reference asset %q", entry.File)
		}
		if err := m.store.PutJSON(ctx, entry.File, entry.SHA256, "public, max-age=31536000, immutable", asset.Content); err != nil {
			return fmt.Errorf("upload reference asset %q: %w", entry.File, err)
		}
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("encode reference manifest: %w", err)
	}
	const key = "manifest.json"
	hash, err := m.store.Hash(ctx, key)
	if err != nil {
		return fmt.Errorf("check public reference manifest: %w", err)
	}
	digest := checksum(data)
	if hash == digest {
		return nil
	}
	if err := m.store.PutJSON(ctx, key, digest, "public, max-age=60", data); err != nil {
		return fmt.Errorf("upload public reference manifest: %w", err)
	}
	return nil
}

func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
