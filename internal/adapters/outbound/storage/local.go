// Package storage holds ObjectStore adapters. Local disk serves development
// (and a single server); the S3-compatible adapter for Internxt is added once
// credentials exist to test it against.
package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"findJobs/internal/ports"

	"github.com/google/uuid"
)

// keyPattern is the only key shape stored or served: generated ids, never
// user-supplied names (system requirements §18), so no path tricks are possible.
// img/ holds public images; resume/ is private (only the gated résumé routes read it).
var keyPattern = regexp.MustCompile(`^(img/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(jpg|png|webp)|` +
	`resume/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(pdf|docx))$`)

var contentTypes = map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
	".pdf": "application/pdf", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}

// ErrNotFound is returned for unknown or malformed keys.
var ErrNotFound = errors.New("file not found")

// Local stores files under a root directory.
type Local struct {
	root string
}

// NewLocal creates the local-disk adapter, creating root if needed.
func NewLocal(root string) (ports.ObjectStore, error) {
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("storage dir: %w", err)
	}
	dirRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open storage root: %w", err)
	}
	defer dirRoot.Close()
	for _, dir := range []string{"img", "resume"} {
		if err := dirRoot.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("storage dir: %w", err)
		}
	}
	return &Local{root: root}, nil
}

// Put stores data under key. The context parameter is kept for interface
// conformance (ports.ObjectStore); underlying os calls are blocking and do
// not accept context, so cancellation is best-effort only.
func (l *Local) Put(ctx context.Context, key, _ string, data []byte) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("invalid storage key %q", key)
	}
	root, err := os.OpenRoot(l.root)
	if err != nil {
		return err
	}
	defer root.Close()

	// Write to a unique temp file and rename, so readers never see half a file.
	tmp := key + "." + uuid.NewString() + ".tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		closeErr := f.Close()
		return errors.Join(err, closeErr, root.Remove(tmp))
	}
	if err := f.Close(); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	if err := root.Rename(tmp, key); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return nil
}

// Get returns a stored file and its content type. The context parameter is
// kept for interface conformance; cancellation is best-effort only.
func (l *Local) Get(ctx context.Context, key string) ([]byte, string, error) {
	if !keyPattern.MatchString(key) {
		return nil, "", ErrNotFound
	}
	root, err := os.OpenRoot(l.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	data, err := root.ReadFile(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	return data, contentTypes[filepath.Ext(key)], err
}

// Delete removes a file; a missing key is not an error. The context parameter
// is kept for interface conformance; cancellation is best-effort only.
func (l *Local) Delete(ctx context.Context, key string) error {
	if !keyPattern.MatchString(key) {
		return nil
	}
	root, err := os.OpenRoot(l.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Remove(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
