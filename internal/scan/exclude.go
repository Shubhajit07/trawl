package scan

import (
	"path"
	"strings"
)

// DefaultExcludes are the names trawl skips unless told otherwise.
//
// Every entry here is filesystem or operating-system bookkeeping, never user
// content. On a NAS these are not a minor saving: @eaDir alone holds a thumbnail
// directory beside every single media file on a Synology, which can easily
// double the number of entries in an index.
//
// Deliberately absent are things like node_modules and .git. They are large, but
// they are the user's files, and silently hiding files someone might search for
// is worse than a bigger index. Exclude them per-scan if you want to.
var DefaultExcludes = []string{
	// trawl's own marker, which carries no information a search would want.
	".trawl-volume",

	// Synology
	"@eaDir",
	"#recycle",

	// Windows and SMB shares
	"$RECYCLE.BIN",
	"System Volume Information",
	"Thumbs.db",
	"desktop.ini",

	// macOS
	".DS_Store",
	".AppleDouble",
	".AppleDB",
	".AppleDesktop",
	".Spotlight-V100",
	".DocumentRevisions-V100",
	".TemporaryItems",
	".Trashes",
	".fseventsd",
	".VolumeIcon.icns",

	// Linux and ZFS
	".zfs",
	"lost+found",
}

// Excluder decides whether an entry name should be skipped.
//
// Patterns are matched against the entry's own name, not its full path, and are
// compared case-insensitively because the same SMB share is case-sensitive from
// Linux and case-insensitive from Windows. A pattern containing '*', '?' or '['
// is treated as a shell-style glob; anything else must match the name exactly.
type Excluder struct {
	exact map[string]bool
	globs []string
}

// NewExcluder builds an Excluder from a list of names and glob patterns. Pass
// DefaultExcludes to get the standard set.
func NewExcluder(patterns []string) *Excluder {
	e := &Excluder{exact: make(map[string]bool)}
	for _, pattern := range patterns {
		lowered := strings.ToLower(pattern)
		if strings.ContainsAny(lowered, "*?[") {
			e.globs = append(e.globs, lowered)
		} else {
			e.exact[lowered] = true
		}
	}
	return e
}

// Skip reports whether an entry with this name should be left out of the index.
func (e *Excluder) Skip(name string) bool {
	lowered := strings.ToLower(name)
	if e.exact[lowered] {
		return true
	}
	for _, glob := range e.globs {
		// A malformed pattern simply never matches; path.Match's error is not
		// worth failing an entire scan over.
		if matched, err := path.Match(glob, lowered); err == nil && matched {
			return true
		}
	}
	return false
}
