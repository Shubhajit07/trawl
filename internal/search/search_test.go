package search

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"trawl/internal/store"
	"trawl/internal/volume"
)

var testTime = time.Unix(1700000000, 0)

// newIndex builds an index containing the given '/'-separated paths, all as
// files on one volume mounted at a temporary directory.
func newIndex(t *testing.T, paths ...string) (*store.Store, store.Volume) {
	t.Helper()

	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("opening index: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	v, err := volume.Register(s, t.TempDir(), "media", "smb")
	if err != nil {
		t.Fatalf("registering volume: %v", err)
	}
	addFiles(t, s, v.ID, paths...)
	return s, v
}

// addFiles writes entries into the index directly, so tests can describe an
// arbitrary tree without creating it on disk.
func addFiles(t *testing.T, s *store.Store, volumeID string, paths ...string) {
	t.Helper()

	// Group entries by their parent so each directory is written once.
	children := make(map[string][]store.File)
	for _, path := range paths {
		parent := parentOf(path)
		children[parent] = append(children[parent], store.File{
			VolumeID:  volumeID,
			RelPath:   path,
			ParentRel: parent,
			Name:      nameOf(path),
			Size:      100,
			ModTime:   testTime,
		})
	}
	for parent, entries := range children {
		err := s.SaveDir(store.DirContents{
			VolumeID: volumeID,
			RelPath:  parent,
			ModTime:  testTime,
			Children: entries,
		}, 1)
		if err != nil {
			t.Fatalf("saving %q: %v", parent, err)
		}
	}
}

func parentOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return ""
}

func nameOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// hitPaths lists the stored paths of the results in rank order.
func hitPaths(results Results) []string {
	paths := make([]string, len(results.Hits))
	for i, hit := range results.Hits {
		paths[i] = hit.File.RelPath
	}
	return paths
}

func TestRunFindsAndRanks(t *testing.T) {
	s, _ := newIndex(t,
		"movies/action/heat.mkv",
		"movies/action/the-heat-is-on.mkv",
		"docs/heated-notes.txt",
	)

	results, err := Run(s, Request{Query: "heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 3 {
		t.Fatalf("want 3 hits, got %v", hitPaths(results))
	}
	if got := results.Hits[0].File.Name; got != "heat.mkv" {
		t.Errorf("want heat.mkv ranked first, got %q (order: %v)", got, hitPaths(results))
	}
}

// Several terms narrow by path, which is how a deep media tree is searched.
func TestRunMatchesTermsAcrossThePath(t *testing.T) {
	s, _ := newIndex(t,
		"movies/action/heat.mkv",
		"movies/comedy/heat-of-the-moment.mkv",
	)

	results, err := Run(s, Request{Query: "action heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if want := []string{"movies/action/heat.mkv"}; len(results.Hits) != 1 || hitPaths(results)[0] != want[0] {
		t.Errorf("want %v, got %v", want, hitPaths(results))
	}
}

// Every term has to appear somewhere, or the result is not what was asked for.
func TestRunRequiresEveryTerm(t *testing.T) {
	s, _ := newIndex(t, "movies/action/heat.mkv")

	results, err := Run(s, Request{Query: "heat documentary"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 0 {
		t.Errorf("want no hits when a term is missing, got %v", hitPaths(results))
	}
}

// A name containing the query verbatim should beat one that merely contains the
// terms separately.
func TestRunPrefersVerbatimNameMatch(t *testing.T) {
	s, _ := newIndex(t,
		"movies/hot fuzz.mkv",
		"movies/fuzz/hot-takes.mkv",
	)

	results, err := Run(s, Request{Query: "hot fuzz"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) == 0 {
		t.Fatal("want at least one hit")
	}
	if got := results.Hits[0].File.RelPath; got != "movies/hot fuzz.mkv" {
		t.Errorf("want the verbatim match first, got %q (order: %v)", got, hitPaths(results))
	}
}

func TestRunFiltersByVolume(t *testing.T) {
	s, _ := newIndex(t, "movies/heat.mkv")

	other, err := volume.Register(s, t.TempDir(), "backup", "nfs")
	if err != nil {
		t.Fatalf("registering second volume: %v", err)
	}
	addFiles(t, s, other.ID, "archive/heat.mkv")

	results, err := Run(s, Request{Query: "heat", Volumes: []string{"backup"}})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 {
		t.Fatalf("want 1 hit from the backup volume, got %v", hitPaths(results))
	}
	if results.Hits[0].Volume.Label != "backup" {
		t.Errorf("want a hit on backup, got %q", results.Hits[0].Volume.Label)
	}
}

func TestRunRejectsUnknownVolumeLabel(t *testing.T) {
	s, _ := newIndex(t, "movies/heat.mkv")

	_, err := Run(s, Request{Query: "heat", Volumes: []string{"nope"}})
	if err == nil {
		t.Fatal("want an error for an unknown volume label")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Errorf("want the unknown label named in the error, got %v", err)
	}
}

func TestRunAppliesStoreFilters(t *testing.T) {
	s, v := newIndex(t)
	addFiles(t, s, v.ID, "a/big.mkv", "a/small.txt")

	// Make big.mkv genuinely big.
	err := s.SaveDir(store.DirContents{
		VolumeID: v.ID,
		RelPath:  "a",
		ModTime:  testTime,
		Children: []store.File{{
			VolumeID: v.ID, RelPath: "a/big.mkv", ParentRel: "a",
			Name: "big.mkv", Size: 9_000_000, ModTime: testTime,
		}},
	}, 2)
	if err != nil {
		t.Fatalf("updating size: %v", err)
	}

	results, err := Run(s, Request{Extensions: []string{"mkv"}, MinSize: 1_000_000})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 || results.Hits[0].File.Name != "big.mkv" {
		t.Errorf("want just big.mkv, got %v", hitPaths(results))
	}
}

// An empty query with filters is a legitimate way to list things.
func TestRunWithEmptyQueryListsEverything(t *testing.T) {
	s, _ := newIndex(t, "a/one.mkv", "a/two.mkv", "a/three.txt")

	results, err := Run(s, Request{Extensions: []string{"mkv"}})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 2 {
		t.Errorf("want 2 mkv files, got %v", hitPaths(results))
	}
}

func TestRunLimitsResultsButReportsTruncation(t *testing.T) {
	var paths []string
	for _, name := range []string{"heat1", "heat2", "heat3", "heat4", "heat5"} {
		paths = append(paths, "movies/"+name+".mkv")
	}
	s, _ := newIndex(t, paths...)

	results, err := Run(s, Request{Query: "heat", Limit: 2})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 2 {
		t.Errorf("want 2 results, got %d", len(results.Hits))
	}
	if results.Considered != 5 {
		t.Errorf("want 5 candidates considered, got %d", results.Considered)
	}
	// The result limit is not truncation: every candidate was still ranked.
	if results.Truncated {
		t.Error("want Truncated false when only the display limit applied")
	}

	// The candidate limit is truncation, because matches went unranked.
	results, err = Run(s, Request{Query: "heat", CandidateLimit: 2})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if !results.Truncated {
		t.Error("want Truncated true when the candidate limit was reached")
	}
}

func TestRunReportsAbsolutePathForMountedVolume(t *testing.T) {
	s, v := newIndex(t, "movies/heat.mkv")

	located, err := volume.Locate(s, v)
	if err != nil {
		t.Fatalf("locating volume: %v", err)
	}

	results, err := Run(s, Request{Query: "heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 {
		t.Fatalf("want 1 hit, got %d", len(results.Hits))
	}

	hit := results.Hits[0]
	if !hit.Mounted {
		t.Fatal("want the volume reported as mounted on this machine")
	}
	want := filepath.Join(located.MountPath, "movies", "heat.mkv")
	if hit.AbsPath != want {
		t.Errorf("want absolute path %q, got %q", want, hit.AbsPath)
	}
}

// An index merged from another machine has volumes with no local mount. Those
// results are still returned, just without an absolute path.
func TestRunHandlesVolumeWithNoLocalMount(t *testing.T) {
	s, _ := newIndex(t)

	if err := s.CreateVolume("remote-vol", "remote", "nfs"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	addFiles(t, s, "remote-vol", "archive/heat.mkv")

	results, err := Run(s, Request{Query: "heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 {
		t.Fatalf("want the remote entry returned, got %d hits", len(results.Hits))
	}
	if results.Hits[0].Mounted {
		t.Error("want Mounted false for a volume never mounted here")
	}
	if results.Hits[0].AbsPath != "" {
		t.Errorf("want no absolute path, got %q", results.Hits[0].AbsPath)
	}
}

// One term goes to the fast name index; several go to the path scan, because a
// term naming a directory would never match a filename.
func TestSplitQuery(t *testing.T) {
	cases := []struct {
		name          string
		terms         []string
		wantName      string
		wantPathTerms []string
	}{
		{"no query", nil, "", nil},
		{"one term uses the name index", []string{"heat"}, "heat", nil},
		{"several terms match the path", []string{"action", "heat"}, "", []string{"action", "heat"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotName, gotPath := splitQuery(tc.terms)
			if gotName != tc.wantName {
				t.Errorf("name query = %q, want %q", gotName, tc.wantName)
			}
			if strings.Join(gotPath, ",") != strings.Join(tc.wantPathTerms, ",") {
				t.Errorf("path terms = %v, want %v", gotPath, tc.wantPathTerms)
			}
		})
	}
}

// Term order must not matter: "heat action" finds the same file as
// "action heat".
func TestRunIsIndifferentToTermOrder(t *testing.T) {
	s, _ := newIndex(t,
		"movies/action/heat.mkv",
		"movies/comedy/heat-of-the-moment.mkv",
	)

	for _, query := range []string{"action heat", "heat action"} {
		results, err := Run(s, Request{Query: query})
		if err != nil {
			t.Fatalf("searching %q: %v", query, err)
		}
		if len(results.Hits) != 1 || results.Hits[0].File.RelPath != "movies/action/heat.mkv" {
			t.Errorf("query %q: want [movies/action/heat.mkv], got %v", query, hitPaths(results))
		}
	}
}

// Results must not shift between identical searches.
func TestRunIsDeterministic(t *testing.T) {
	s, _ := newIndex(t,
		"a/heat.mkv",
		"b/heat.mkv",
		"c/heat.mkv",
	)

	first, err := Run(s, Request{Query: "heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	for i := 0; i < 5; i++ {
		again, err := Run(s, Request{Query: "heat"})
		if err != nil {
			t.Fatalf("searching: %v", err)
		}
		if strings.Join(hitPaths(again), ",") != strings.Join(hitPaths(first), ",") {
			t.Fatalf("order changed between runs: %v then %v",
				hitPaths(first), hitPaths(again))
		}
	}
}

// When nothing contains the query intact, the looser character-order search
// takes over rather than reporting nothing.
func TestRunFallsBackToSubsequence(t *testing.T) {
	s, _ := newIndex(t, "movies/comedy/hot fuzz.mkv", "movies/action/heat.mkv")

	results, err := Run(s, Request{Query: "hotfuzz"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 {
		t.Fatalf("want the spaced name found, got %v", hitPaths(results))
	}
	if results.Hits[0].File.Name != "hot fuzz.mkv" {
		t.Errorf("want hot fuzz.mkv, got %q", results.Hits[0].File.Name)
	}
	if !results.Approximate {
		t.Error("want Approximate set so the weaker match is not presented as exact")
	}
}

// An exact match must never trigger the fallback, since that would both slow
// searches down and mislabel good results.
func TestRunDoesNotFallBackOnExactMatch(t *testing.T) {
	s, _ := newIndex(t, "movies/action/heat.mkv")

	results, err := Run(s, Request{Query: "heat"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 1 {
		t.Fatalf("want 1 hit, got %v", hitPaths(results))
	}
	if results.Approximate {
		t.Error("want Approximate false when the query matched intact")
	}
}

func TestRunReportsNothingWhenTrulyAbsent(t *testing.T) {
	s, _ := newIndex(t, "movies/action/heat.mkv")

	results, err := Run(s, Request{Query: "zzzzqqqq"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(results.Hits) != 0 {
		t.Errorf("want no hits, got %v", hitPaths(results))
	}
}
