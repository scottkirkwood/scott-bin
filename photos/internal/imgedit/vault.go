package imgedit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Vault manages non-destructive storage of untouched original JPEGs in OriginalsRoot
// (e.g. ~/Pictures/originals) and trashed photos in TrashRoot (e.g. ~/Pictures/trash),
// mirroring relative paths from LibraryRoot (~/Pictures/organized).
type Vault struct {
	LibraryRoot   string
	OriginalsRoot string
	TrashRoot     string
}

func (v Vault) cleanRel(relPath string) (string, error) {
	if v.LibraryRoot == "" || v.OriginalsRoot == "" {
		return "", errors.New("vault roots must not be empty")
	}
	clean := filepath.Clean(filepath.FromSlash(relPath))
	if clean == "." || clean == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid relative photo path %q", relPath)
	}
	return clean, nil
}

// LibraryPath returns the absolute path inside LibraryRoot for relPath.
func (v Vault) LibraryPath(relPath string) (string, error) {
	clean, err := v.cleanRel(relPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(v.LibraryRoot, clean), nil
}

// OriginalPath returns the absolute path inside OriginalsRoot for relPath.
func (v Vault) OriginalPath(relPath string) (string, error) {
	clean, err := v.cleanRel(relPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(v.OriginalsRoot, clean), nil
}

// TrashPath returns the absolute path inside TrashRoot for relPath.
func (v Vault) TrashPath(relPath string) (string, error) {
	if v.TrashRoot == "" {
		return "", errors.New("trash root must not be empty")
	}
	clean, err := v.cleanRel(relPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(v.TrashRoot, clean), nil
}

// HasOriginal reports whether an untouched original backup exists for relPath.
func (v Vault) HasOriginal(relPath string) bool {
	origPath, err := v.OriginalPath(relPath)
	if err != nil {
		return false
	}
	st, err := os.Stat(origPath)
	return err == nil && !st.IsDir()
}

// EnsureBackedUp copies the current library file to OriginalsRoot/<relPath> if and only if
// no backup exists there yet. Existing originals are never overwritten.
func (v Vault) EnsureBackedUp(relPath string) (origPath string, created bool, err error) {
	libPath, err := v.LibraryPath(relPath)
	if err != nil {
		return "", false, err
	}
	origPath, err = v.OriginalPath(relPath)
	if err != nil {
		return "", false, err
	}

	if st, err := os.Stat(origPath); err == nil && !st.IsDir() {
		return origPath, false, nil
	}

	srcInfo, err := os.Stat(libPath)
	if err != nil {
		return "", false, fmt.Errorf("stat library photo %s: %w", libPath, err)
	}
	if mkErr := os.MkdirAll(filepath.Dir(origPath), 0o755); mkErr != nil {
		return "", false, fmt.Errorf("mkdir originals dir: %w", mkErr)
	}

	if err := copyFileAtomic(libPath, origPath, srcInfo.Mode().Perm(), srcInfo.ModTime()); err != nil {
		return "", false, fmt.Errorf("backup original to %s: %w", origPath, err)
	}
	return origPath, true, nil
}

// Revert restores OriginalsRoot/<relPath> back to LibraryRoot/<relPath> (bumping mtime to now
// so Immich and thumbnail caches detect the restored image) and removes the vault copy.
func (v Vault) Revert(relPath string) error {
	libPath, err := v.LibraryPath(relPath)
	if err != nil {
		return err
	}
	origPath, err := v.OriginalPath(relPath)
	if err != nil {
		return err
	}

	origInfo, err := os.Stat(origPath)
	if err != nil {
		return fmt.Errorf("original backup not found for %s: %w", relPath, err)
	}
	if mkErr := os.MkdirAll(filepath.Dir(libPath), 0o755); mkErr != nil {
		return mkErr
	}

	if err := copyFileAtomic(origPath, libPath, origInfo.Mode().Perm(), time.Now()); err != nil {
		return fmt.Errorf("restore original to %s: %w", libPath, err)
	}
	if err := os.Remove(origPath); err != nil {
		return fmt.Errorf("remove restored backup %s: %w", origPath, err)
	}

	// Clean up empty month/year directories inside OriginalsRoot (stopping at OriginalsRoot).
	pruneEmptyParents(origPath, v.OriginalsRoot)
	return nil
}

// Trash moves LibraryRoot/<relPath> (along with any .xmp sidecar and OriginalsRoot backup)
// into TrashRoot/<relPath>, hiding it from the library and Immich while allowing instant undo.
func (v Vault) Trash(relPath string) error {
	libPath, err := v.LibraryPath(relPath)
	if err != nil {
		return err
	}
	trashPath, err := v.TrashPath(relPath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(libPath); err != nil {
		return fmt.Errorf("photo not found to trash (%s): %w", relPath, err)
	}
	if err := moveFileSafe(libPath, trashPath, time.Time{}); err != nil {
		return fmt.Errorf("move %s to trash: %w", relPath, err)
	}
	if _, err := os.Stat(libPath + ".xmp"); err == nil {
		if xErr := moveFileSafe(libPath+".xmp", trashPath+".xmp", time.Time{}); xErr != nil {
			return fmt.Errorf("move %s.xmp to trash: %w", relPath, xErr)
		}
	}
	if origPath, oErr := v.OriginalPath(relPath); oErr == nil {
		if _, err := os.Stat(origPath); err == nil {
			if mErr := moveFileSafe(origPath, trashPath+".orig", time.Time{}); mErr != nil {
				return fmt.Errorf("move original backup for %s to trash: %w", relPath, mErr)
			}
			pruneEmptyParents(origPath, v.OriginalsRoot)
		}
	}
	pruneEmptyParents(libPath, v.LibraryRoot)
	return nil
}

// Untrash restores TrashRoot/<relPath> (and any accompanying .xmp and .orig backup) back into LibraryRoot.
func (v Vault) Untrash(relPath string) error {
	libPath, err := v.LibraryPath(relPath)
	if err != nil {
		return err
	}
	trashPath, err := v.TrashPath(relPath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(trashPath); err != nil {
		return fmt.Errorf("trashed photo not found (%s): %w", relPath, err)
	}
	if err := moveFileSafe(trashPath, libPath, time.Now()); err != nil {
		return fmt.Errorf("restore %s from trash: %w", relPath, err)
	}
	if _, err := os.Stat(trashPath + ".xmp"); err == nil {
		if xErr := moveFileSafe(trashPath+".xmp", libPath+".xmp", time.Now()); xErr != nil {
			return fmt.Errorf("restore %s.xmp from trash: %w", relPath, xErr)
		}
	}
	if origPath, oErr := v.OriginalPath(relPath); oErr == nil {
		if _, err := os.Stat(trashPath + ".orig"); err == nil {
			if mErr := moveFileSafe(trashPath+".orig", origPath, time.Time{}); mErr != nil {
				return fmt.Errorf("restore original backup for %s: %w", relPath, mErr)
			}
		}
	}
	pruneEmptyParents(trashPath, v.TrashRoot)
	return nil
}

func moveFileSafe(src, dst string, mtime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		if !mtime.IsZero() {
			_ = os.Chtimes(dst, mtime, mtime)
		}
		return nil
	}
	targetTime := srcInfo.ModTime()
	if !mtime.IsZero() {
		targetTime = mtime
	}
	if err := copyFileAtomic(src, dst, srcInfo.Mode().Perm(), targetTime); err != nil {
		return err
	}
	return os.Remove(src)
}

func pruneEmptyParents(filePath, stopAtRoot string) {
	if stopAtRoot == "" {
		return
	}
	cleanRoot := filepath.Clean(stopAtRoot)
	dir := filepath.Dir(filePath)
	for dir != cleanRoot && strings.HasPrefix(dir, cleanRoot+string(filepath.Separator)) {
		if err := os.Remove(dir); err != nil {
			break
		}
		dir = filepath.Dir(dir)
	}
}

func copyFileAtomic(src, dst string, perm os.FileMode, mtime time.Time) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := fmt.Sprintf("%s.tmp.%d", dst, os.Getpid())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if !mtime.IsZero() {
		_ = os.Chtimes(tmp, mtime, mtime)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
