package volume

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// Relative paths in the index always use '/' as the separator, on every
// operating system, and never start with one. The volume root is "".
//
// The functions here are the only place that converts between those stored
// paths and the native paths the operating system wants. Keeping the conversion
// in one place is what makes an index built on Linux usable on Windows.

// ToAbs builds a native absolute path from a mount path and a stored relative
// path. On Windows this turns "movies/action" into `movies\action` and joins it
// onto, say, `\\nas\media`.
func ToAbs(mountPath, relPath string) string {
	if relPath == "" {
		return mountPath
	}
	return filepath.Join(mountPath, filepath.FromSlash(relPath))
}

// ToRel converts a native absolute path into a path relative to mountPath,
// using '/' separators.
//
// It fails if absPath is not actually inside mountPath, which would otherwise
// produce a stored path full of ".." segments that no other machine could
// resolve.
func ToRel(mountPath, absPath string) (string, error) {
	rel, err := filepath.Rel(mountPath, absPath)
	if err != nil {
		return "", fmt.Errorf("path %s is not under %s: %w", absPath, mountPath, err)
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		return "", nil // absPath is the volume root
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("path %s escapes volume root %s", absPath, mountPath)
	}
	return rel, nil
}

// Child returns the stored path of an entry named name inside parentRel.
func Child(parentRel, name string) string {
	if parentRel == "" {
		return name
	}
	return parentRel + "/" + name
}

// Parent returns the stored path of the directory containing relPath, or "" if
// relPath sits at the volume root.
func Parent(relPath string) string {
	dir := path.Dir(relPath)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}
