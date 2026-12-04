package reference

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"findJobs/internal/domain/reference"
	"findJobs/internal/ports"
)

func TestMirrorPublishesManifestAfterFiles(t *testing.T) {
	ctx := context.Background()
	const skills = "skills-20261202T000000Z-01234567.json"
	const locations = "locations-20261202T000000Z-01234567.json"
	const manifest = "manifest.json"
	assets := mirrorAssets{data: map[string][]byte{skills: []byte("[1]"), locations: []byte("[2]")}}
	assets.manifest = map[string]reference.ManifestEntry{
		"skills":    {File: skills, SHA256: checksum(assets.data[skills])},
		"locations": {File: locations, SHA256: checksum(assets.data[locations])},
	}
	store := &mirrorStore{data: map[string][]byte{manifest: []byte("{}")}, failKey: skills}
	mirror := NewMirror(assets, store)

	if err := mirror.Publish(ctx); err == nil {
		t.Fatal("expected asset upload failure")
	}
	if got := string(store.data[manifest]); got != "{}" {
		t.Fatalf("manifest changed after failed asset upload: %s", got)
	}

	store.failKey = ""
	if err := mirror.Publish(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{locations, skills, manifest}; !reflect.DeepEqual(store.writes, want) {
		t.Fatalf("writes = %v, want %v", store.writes, want)
	}
	var published map[string]reference.ManifestEntry
	if err := json.Unmarshal(store.data[manifest], &published); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(published, assets.manifest) {
		t.Fatalf("published manifest = %#v, want %#v", published, assets.manifest)
	}

	store.writes = nil
	if err := mirror.Publish(ctx); err != nil || len(store.writes) != 0 {
		t.Fatalf("unchanged publish: writes = %v, err = %v", store.writes, err)
	}

	delete(store.data, locations)
	if err := mirror.Publish(ctx); err != nil || !reflect.DeepEqual(store.writes, []string{locations}) {
		t.Fatalf("repair missing object: writes = %v, err = %v", store.writes, err)
	}
}

type mirrorAssets struct {
	ports.AssetRepository
	manifest map[string]reference.ManifestEntry
	data     map[string][]byte
}

func (m mirrorAssets) Manifest(context.Context) (map[string]reference.ManifestEntry, error) {
	return m.manifest, nil
}

func (m mirrorAssets) Get(_ context.Context, file string) (*reference.Asset, error) {
	return &reference.Asset{File: file, Content: m.data[file]}, nil
}

type mirrorStore struct {
	data    map[string][]byte
	writes  []string
	failKey string
}

func (s *mirrorStore) Hash(_ context.Context, key string) (string, error) {
	if data, ok := s.data[key]; ok {
		return checksum(data), nil
	}
	return "", nil
}

func (s *mirrorStore) PutJSON(_ context.Context, key, _, _ string, data []byte) error {
	if key == s.failKey {
		return errors.New("upload unavailable")
	}
	s.data[key] = data
	s.writes = append(s.writes, key)
	return nil
}
