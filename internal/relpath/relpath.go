// Package relpath converts between the paths trawl stores and the paths the
// operating system wants.
//
// Stored paths are relative to their volume's root, always use '/' as the
// separator regardless of platform, and never begin with one. The volume root
// itself is the empty string. That convention is what allows an index built on
// Linux to be read on Windows, and a share to keep its recorded contents after
// it is remounted somewhere else.
//
// Every conversion between the two lives here, so there is exactly one place to
// look when a path comes out wrong.
package relpath

import (
	"path"
	"path/filepath"
)

// ToAbs builds a native absolute path from a mount path and a stored relative
// path. On Windows this turns "movies/action" into `movies\action` before
// joining it onto, say, `\\nas\media`.
func ToAbs(mountPath, relPath string) string {
	if relPath == "" {
		return mountPath
	}
	return filepath.Join(mountPath, filepath.FromSlash(relPath))
}

// Child returns the stored path of an entry named name inside parentRel.
func Child(parentRel, name string) string {
	if parentRel == "" {
		return name
	}
	return parentRel + "/" + name
}

// Parent returns the stored path of the directory containing relPath, or "" when
// relPath sits directly at the volume root.
func Parent(relPath string) string {
	dir := path.Dir(relPath)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// Name returns the final segment of relPath. The volume root has no name.
func Name(relPath string) string {
	if relPath == "" {
		return ""
	}
	return path.Base(relPath)
}
