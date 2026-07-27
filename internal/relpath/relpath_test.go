package relpath

import (
	"path/filepath"
	"testing"
)

func TestToRelAndBack(t *testing.T) {
	mount := filepath.Join("/mnt", "media")

	cases := []struct {
		name    string
		abs     string
		wantRel string
	}{
		{"volume root", mount, ""},
		{"direct child", filepath.Join(mount, "movie.mkv"), "movie.mkv"},
		{"nested", filepath.Join(mount, "movies", "action", "x.mkv"), "movies/action/x.mkv"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel, err := ToRel(mount, tc.abs)
			if err != nil {
				t.Fatalf("ToRel(%s): %v", tc.abs, err)
			}
			if rel != tc.wantRel {
				t.Fatalf("want rel %q, got %q", tc.wantRel, rel)
			}
			if back := ToAbs(mount, rel); back != tc.abs {
				t.Fatalf("round trip: want %q, got %q", tc.abs, back)
			}
		})
	}
}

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

func TestToRelRejectsPathsOutsideTheVolume(t *testing.T) {
	mount := filepath.Join("/mnt", "media")
	for _, outside := range []string{
		filepath.Join("/mnt", "other", "x"),
		filepath.Join("/mnt"),
	} {
		if rel, err := ToRel(mount, outside); err == nil {
			t.Errorf("want an error for %q outside the volume root, got %q", outside, rel)
		}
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
