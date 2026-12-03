package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

var (
	// ErrInvalidStorageKey indicates a malformed or unsafe object storage key.
	ErrInvalidStorageKey = errors.New("invalid storage key")
)

// ReadSeekCloser combines io.ReadSeeker and io.Closer for streaming blobs and
// derived variants through http.ServeContent across local and object backends.
type ReadSeekCloser interface {
	io.ReadSeeker
	io.Closer
}

// ObjectInfo describes basic metadata for a stored object.
type ObjectInfo struct {
	Size    int64
	ModTime time.Time
}

// Backend abstracts content-addressed and derived object storage.
type Backend interface {
	Put(ctx context.Context, key string, r io.Reader) (int64, error)
	Open(ctx context.Context, key string) (ReadSeekCloser, ObjectInfo, error)
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
}

// LocalFSBackend stores objects under a local filesystem root directory with
// 0700 directories, 0600 files, and atomic temp-write + rename semantics.
type LocalFSBackend struct {
	rootDir string
}

// NewLocalFSBackend initializes a LocalFSBackend rooted at rootDir (created with 0700).
func NewLocalFSBackend(rootDir string) (*LocalFSBackend, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, errors.New("rootDir is required")
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve rootDir: %w", err)
	}
	if err := os.MkdirAll(absRoot, blobDirPerm); err != nil {
		return nil, fmt.Errorf("create backend rootDir: %w", err)
	}
	return &LocalFSBackend{rootDir: absRoot}, nil
}

// RootDir returns the absolute root directory managed by this backend.
func (b *LocalFSBackend) RootDir() string {
	return b.rootDir
}

// cleanKey validates a relative slash-separated storage key, rejecting empty keys,
// leading slashes, backslashes, NUL bytes, and "." / ".." traversal segments.
func cleanKey(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") || strings.ContainsRune(key, '\x00') {
		return "", ErrInvalidStorageKey
	}
	segments := strings.Split(key, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrInvalidStorageKey
		}
	}
	cleaned := path.Clean(key)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", ErrInvalidStorageKey
	}
	return cleaned, nil
}

func (b *LocalFSBackend) resolvePath(key string) (string, error) {
	cleaned, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	full := filepath.Join(b.rootDir, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(b.rootDir, full)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ErrInvalidStorageKey
	}
	return full, nil
}

// Put writes r atomically to key with 0600 permissions inside a 0700 directory tree.
func (b *LocalFSBackend) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if r == nil {
		return 0, errors.New("reader is required")
	}
	destPath, err := b.resolvePath(key)
	if err != nil {
		return 0, err
	}
	parentDir := filepath.Dir(destPath)
	if err := os.MkdirAll(parentDir, blobDirPerm); err != nil {
		return 0, fmt.Errorf("create object dir: %w", err)
	}

	tmpFile, err := os.CreateTemp(parentDir, ".tmp-*")
	if err != nil {
		return 0, fmt.Errorf("create temp object file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		_ = tmpFile.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	n, err := io.Copy(tmpFile, r)
	if err != nil {
		return 0, fmt.Errorf("write temp object: %w", err)
	}
	if err := tmpFile.Chmod(blobFilePerm); err != nil {
		return 0, fmt.Errorf("chmod temp object: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return 0, fmt.Errorf("fsync temp object: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, fmt.Errorf("close temp object: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return 0, fmt.Errorf("commit object: %w", err)
	}
	cleanup = false
	return n, nil
}

// Open opens key for seeking/streaming and returns its ObjectInfo.
func (b *LocalFSBackend) Open(ctx context.Context, key string) (ReadSeekCloser, ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, ObjectInfo{}, err
	}
	destPath, err := b.resolvePath(key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	// #nosec G304 -- destPath is verified by resolvePath/cleanKey to stay inside b.rootDir
	f, err := os.Open(destPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectInfo{}, ErrBlobNotFound
		}
		return nil, ObjectInfo{}, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, ObjectInfo{}, err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, ObjectInfo{}, ErrInvalidStorageKey
	}
	return f, ObjectInfo{
		Size:    info.Size(),
		ModTime: info.ModTime(),
	}, nil
}

// Delete removes key from disk; missing objects succeed idempotently.
func (b *LocalFSBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	destPath, err := b.resolvePath(key)
	if err != nil {
		return err
	}
	err = os.Remove(destPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Exists reports whether key is present as a regular file.
func (b *LocalFSBackend) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	destPath, err := b.resolvePath(key)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(destPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return !info.IsDir(), nil
}
