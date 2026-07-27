package relpath

import (
	"path/filepath"
	"testing"
)

// Stored paths always use forward slashes so an index is portable between
// operating systems, but the native path handed to the OS must use the local
// separator.
func TestToAbsUsesNativeSeparators(t *testing.T) {
	got := ToAbs(filepath.Join("/mnt", "media"), "movies/action/x.mkv")
	want := filepath.Join("/mnt", "media", "movies", "action", "x.mkv")
	if got != want {
		t.Errorf("want %q, got %q", want, got)
	}
}

func TestToAbs(t *testing.T) {
	mount := filepath.Join("/mnt", "media")
	cases := []struct {
		name string
		rel  string
		want string
	}{
		{"volume root", "", mount},
		{"direct child", "movie.mkv", filepath.Join(mount, "movie.mkv")},
		{"nested", "movies/action/x.mkv", filepath.Join(mount, "movies", "action", "x.mkv")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ToAbs(mount, tc.rel); got != tc.want {
				t.Errorf("ToAbs(%q, %q) = %q, want %q", mount, tc.rel, got, tc.want)
			}
		})
	}
}

func TestChild(t *testing.T) {
	cases := []struct{ parent, name, want string }{
		{"", "movie.mkv", "movie.mkv"},
		{"movies", "x.mkv", "movies/x.mkv"},
		{"movies/action", "x.mkv", "movies/action/x.mkv"},
	}
	for _, tc := range cases {
		if got := Child(tc.parent, tc.name); got != tc.want {
			t.Errorf("Child(%q, %q) = %q, want %q", tc.parent, tc.name, got, tc.want)
		}
	}
}

func TestParentAndName(t *testing.T) {
	cases := []struct{ rel, wantParent, wantName string }{
		{"", "", ""},
		{"movie.mkv", "", "movie.mkv"},
		{"movies/x.mkv", "movies", "x.mkv"},
		{"movies/action/x.mkv", "movies/action", "x.mkv"},
	}
	for _, tc := range cases {
		if got := Parent(tc.rel); got != tc.wantParent {
			t.Errorf("Parent(%q) = %q, want %q", tc.rel, got, tc.wantParent)
		}
		if got := Name(tc.rel); got != tc.wantName {
			t.Errorf("Name(%q) = %q, want %q", tc.rel, got, tc.wantName)
		}
	}
}
