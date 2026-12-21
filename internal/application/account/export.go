package account

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
)

func (s *service) Export(ctx context.Context, userID string) ([]byte, error) {
	snapshot, err := s.repo.ExportSnapshot(ctx, userID)
	if err != nil {
		return nil, err
	}

	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create("personal-data.json")
	if err != nil {
		return nil, fmt.Errorf("create personal data entry: %w", err)
	}
	if _, err := entry.Write(snapshot.Data); err != nil {
		return nil, fmt.Errorf("write personal data entry: %w", err)
	}
	for _, file := range []struct {
		key, name  string
		extensions map[string]string
	}{
		{snapshot.PhotoKey, "files/profile-photo", map[string]string{
			"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp",
		}},
		{snapshot.ResumeKey, "files/resume", map[string]string{
			"application/pdf": ".pdf",
			"application/vnd.openxmlformats-officedocument.wordprocessingml.document": ".docx",
		}},
	} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if file.key == "" {
			continue
		}
		data, contentType, err := s.store.Get(ctx, file.key)
		if err != nil {
			return nil, fmt.Errorf("read %s for export: %w", file.name, err)
		}
		extension, ok := file.extensions[contentType]
		if !ok {
			return nil, fmt.Errorf("unexpected content type for %s", file.name)
		}
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: file.name + extension, Method: zip.Store})
		if err != nil {
			return nil, fmt.Errorf("create %s entry: %w", file.name, err)
		}
		if _, err := entry.Write(data); err != nil {
			return nil, fmt.Errorf("write %s entry: %w", file.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish personal data archive: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}
