package media

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

// Store manages content-addressed, single-copy, atomically written media assets.
type Store struct {
	rootDir string
}

func NewStore(rootDir string) (*Store, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("create media dir %s: %w", rootDir, err)
	}
	return &Store{rootDir: rootDir}, nil
}

func (s *Store) RootDir() string {
	return s.rootDir
}

func (s *Store) ResolvePath(relPath string) string {
	return filepath.Join(s.rootDir, filepath.FromSlash(relPath))
}

// IngestFile hashes srcPath streamingly, deduplicates by SHA-256, and writes atomically if new.
func (s *Store) IngestFile(srcPath, kind, origName string, durationSec int) (*model.MediaAsset, bool, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return nil, false, fmt.Errorf("open media %s: %w", srcPath, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("stat media %s: %w", srcPath, err)
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, false, fmt.Errorf("hash media %s: %w", srcPath, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))

	if origName == "" {
		origName = filepath.Base(srcPath)
	}
	ext := strings.ToLower(filepath.Ext(origName))
	if ext == "" {
		ext = strings.ToLower(filepath.Ext(srcPath))
	}
	if kind == "" {
		kind = "other"
	}

	relPath := path.Join(kind, sum[:2], sum+ext)
	dstPath := filepath.Join(s.rootDir, filepath.FromSlash(relPath))

	asset := &model.MediaAsset{
		SHA256:      sum,
		Kind:        kind,
		Ext:         ext,
		RelPath:     relPath,
		SizeBytes:   info.Size(),
		OrigName:    origName,
		DurationSec: durationSec,
		CreatedAt:   time.Now().Unix(),
	}

	if dstInfo, err := os.Stat(dstPath); err == nil && dstInfo.Size() == info.Size() {
		return asset, true, nil
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return nil, false, fmt.Errorf("mkdir media bucket: %w", err)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, fmt.Errorf("seek media %s: %w", srcPath, err)
	}

	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", dstPath, os.Getpid(), time.Now().UnixNano())
	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, false, fmt.Errorf("create temp media %s: %w", tmpPath, err)
	}

	if _, err := io.Copy(tmpFile, f); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpPath)
		return nil, false, fmt.Errorf("copy media %s: %w", srcPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpPath)
		return nil, false, fmt.Errorf("sync media %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, false, fmt.Errorf("close temp media %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		// If another process/race already wrote dstPath, verify and treat as deduped.
		if dstInfo, statErr := os.Stat(dstPath); statErr == nil && dstInfo.Size() == info.Size() {
			_ = os.Remove(tmpPath)
			return asset, true, nil
		}
		_ = os.Remove(tmpPath)
		return nil, false, fmt.Errorf("atomic rename media %s -> %s: %w", tmpPath, dstPath, err)
	}

	return asset, false, nil
}
