package dupes

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trawl/internal/scan"
	"trawl/internal/store"
	"trawl/internal/volume"
)

// newFixture creates a real directory tree, indexes it, and returns the store.
// Duplicate detection reads actual file contents, so the files must exist.
func newFixture(t *testing.T, files map[string]string) *store.Store {
	t.Helper()

	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("opening index: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	root := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("creating directory for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", rel, err)
		}
	}

	v, err := volume.Register(s, root, "media", "local")
	if err != nil {
		t.Fatalf("registering volume: %v", err)
	}
	located, err := volume.Locate(s, v)
	if err != nil {
		t.Fatalf("locating volume: %v", err)
	}
	result, err := scan.Run(s, located, scan.Options{Excludes: scan.DefaultExcludes})
	if err != nil {
		t.Fatalf("scanning: %v", err)
	}
	if !result.Completed {
		t.Fatalf("scan did not complete: %v", result.Failures)
	}
	return s
}

// groupNames lists the file names in each group, for readable assertions.
func groupNames(g Group) []string {
	names := make([]string, len(g.Files))
	for i, f := range g.Files {
		names[i] = f.Name
	}
	return names
}

func TestFindIdentifiesIdenticalFiles(t *testing.T) {
	same := strings.Repeat("identical content ", 100)
	s := newFixture(t, map[string]string{
		"a/first.bin":  same,
		"b/second.bin": same,
		"c/unique.bin": strings.Repeat("something else ", 100),
	})

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}

	if len(result.Groups) != 1 {
		t.Fatalf("want 1 duplicate group, got %d", len(result.Groups))
	}
	names := groupNames(result.Groups[0])
	if len(names) != 2 {
		t.Errorf("want 2 files in the group, got %v", names)
	}
	for _, name := range names {
		if name == "unique.bin" {
			t.Error("a file with different content should not be grouped")
		}
	}
}

// Files of the same size but different content must not be reported. This is the
// case that a size-only comparison would get wrong.
func TestFindRejectsSameSizeDifferentContent(t *testing.T) {
	s := newFixture(t, map[string]string{
		"a.bin": strings.Repeat("A", 5000),
		"b.bin": strings.Repeat("B", 5000),
	})

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(result.Groups) != 0 {
		t.Errorf("want no groups, got %v", groupNames(result.Groups[0]))
	}
	if result.Candidates != 2 {
		t.Errorf("want both files treated as candidates, got %d", result.Candidates)
	}
}

// Files larger than HeadSize that share a size and an identical first 64KB but
// differ later must only be caught by the full hash. This is exactly what Quick
// mode trades away.
func TestFindDistinguishesFilesDifferingAfterTheHead(t *testing.T) {
	head := strings.Repeat("x", HeadSize)
	s := newFixture(t, map[string]string{
		"a.bin": head + "tail-one",
		"b.bin": head + "tail-two",
	})

	full, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(full.Groups) != 0 {
		t.Errorf("a full comparison should separate these files, got %d group(s)", len(full.Groups))
	}

	quick, err := Find(s, Options{MinSize: -1, Quick: true})
	if err != nil {
		t.Fatalf("finding duplicates quickly: %v", err)
	}
	if len(quick.Groups) != 1 {
		t.Errorf("quick mode compares only the head, so it should group these: got %d group(s)",
			len(quick.Groups))
	}
}

func TestFindRespectsMinimumSize(t *testing.T) {
	small := strings.Repeat("s", 500)
	s := newFixture(t, map[string]string{
		"a/small.bin": small,
		"b/small.bin": small,
	})

	result, err := Find(s, Options{MinSize: 1000})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(result.Groups) != 0 {
		t.Errorf("want small files ignored, got %d group(s)", len(result.Groups))
	}
	if result.Candidates != 0 {
		t.Errorf("want no candidates below the minimum size, got %d", result.Candidates)
	}
}

// Three copies of the same file are one group, and the reclaimable space is the
// size of two of them.
func TestGroupWastedSpace(t *testing.T) {
	content := strings.Repeat("z", 4000)
	s := newFixture(t, map[string]string{
		"a.bin": content,
		"b.bin": content,
		"c.bin": content,
	})

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("want 1 group of 3, got %d groups", len(result.Groups))
	}
	group := result.Groups[0]
	if len(group.Files) != 3 {
		t.Fatalf("want 3 files, got %v", groupNames(group))
	}
	if want := int64(2 * len(content)); group.Wasted() != want {
		t.Errorf("want %d wasted bytes, got %d", want, group.Wasted())
	}
}

func TestGroupsAreSortedByWastedSpace(t *testing.T) {
	big := strings.Repeat("b", 9000)
	small := strings.Repeat("s", 3000)
	s := newFixture(t, map[string]string{
		"big-1.bin":   big,
		"big-2.bin":   big,
		"small-1.bin": small,
		"small-2.bin": small,
	})

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(result.Groups) != 2 {
		t.Fatalf("want 2 groups, got %d", len(result.Groups))
	}
	if result.Groups[0].Wasted() < result.Groups[1].Wasted() {
		t.Errorf("want the biggest waste first, got %d then %d",
			result.Groups[0].Wasted(), result.Groups[1].Wasted())
	}
}

func TestFindRejectsUnknownVolumeLabel(t *testing.T) {
	s := newFixture(t, map[string]string{"a.bin": "content"})

	_, err := Find(s, Options{Volumes: []string{"nope"}})
	if err == nil {
		t.Fatal("want an error for an unknown volume label")
	}
	if !strings.Contains(err.Error(), "nope") {
		t.Errorf("want the label named in the error, got %v", err)
	}
}

// Volumes with no mount on this machine cannot be read, so their files are
// counted as skipped rather than silently ignored.
func TestFindSkipsUnmountedVolumes(t *testing.T) {
	content := strings.Repeat("q", 4000)
	s := newFixture(t, map[string]string{"a.bin": content, "b.bin": content})

	if err := s.CreateVolume("remote-vol", "remote", "nfs"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	remote := []store.File{
		{VolumeID: "remote-vol", RelPath: "x.bin", Name: "x.bin", Size: 4000},
		{VolumeID: "remote-vol", RelPath: "y.bin", Name: "y.bin", Size: 4000},
	}
	err := s.SaveDir(store.DirContents{VolumeID: "remote-vol", Children: remote}, 1)
	if err != nil {
		t.Fatalf("adding remote entries: %v", err)
	}

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if result.Skipped != 2 {
		t.Errorf("want 2 unreachable files counted as skipped, got %d", result.Skipped)
	}
	if len(result.Groups) != 1 {
		t.Errorf("want the local duplicates still found, got %d group(s)", len(result.Groups))
	}
}

func TestProgressIsReported(t *testing.T) {
	content := strings.Repeat("p", 4000)
	s := newFixture(t, map[string]string{"a.bin": content, "b.bin": content})

	calls := 0
	_, err := Find(s, Options{MinSize: -1, Progress: func(read int) {
		calls++
		if read < 1 {
			t.Errorf("progress reported a non-positive count: %d", read)
		}
	}})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if calls == 0 {
		t.Error("want progress to be reported at least once")
	}
}

func TestHashFileRespectsLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(path, []byte("headTAIL"), 0o644); err != nil {
		t.Fatalf("writing file: %v", err)
	}

	head, err := hashFile(path, 4)
	if err != nil {
		t.Fatalf("hashing head: %v", err)
	}
	whole, err := hashFile(path, 0)
	if err != nil {
		t.Fatalf("hashing whole file: %v", err)
	}
	if head == whole {
		t.Error("want a limited read to differ from a full read")
	}

	// The same prefix must hash the same regardless of what follows it.
	other := filepath.Join(dir, "other.bin")
	if err := os.WriteFile(other, []byte("headDIFFERENT"), 0o644); err != nil {
		t.Fatalf("writing file: %v", err)
	}
	otherHead, err := hashFile(other, 4)
	if err != nil {
		t.Fatalf("hashing other head: %v", err)
	}
	if head != otherHead {
		t.Error("want identical prefixes to hash identically")
	}
}

// Two files that begin with identical content but are different lengths are not
// duplicates. Only the first 64KB is read in the cheap pass, so their digests
// agree; the size has to be part of the grouping key or they would be reported
// together, under a single wrong size.
func TestFindSeparatesSameHeadDifferentLength(t *testing.T) {
	head := strings.Repeat("\x00", HeadSize)
	s := newFixture(t, map[string]string{
		// A shared prefix, then different lengths. Each length appears twice so
		// both survive the size-grouping pass and reach the hashing stage.
		"short-a.bin": head + strings.Repeat("s", 100),
		"short-b.bin": head + strings.Repeat("s", 100),
		"long-a.bin":  head + strings.Repeat("l", 9000),
		"long-b.bin":  head + strings.Repeat("l", 9000),
	})

	result, err := Find(s, Options{MinSize: -1})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}

	if len(result.Groups) != 2 {
		t.Fatalf("want 2 separate groups, got %d", len(result.Groups))
	}
	for _, group := range result.Groups {
		if len(group.Files) != 2 {
			t.Errorf("want 2 files per group, got %v", groupNames(group))
		}
		// Every file in a group must actually be the size the group claims.
		for _, file := range group.Files {
			if file.Size != group.Size {
				t.Errorf("group reports size %d but %s is %d",
					group.Size, file.Name, file.Size)
			}
		}
	}
}

// Progress must never be reported as a fraction that overshoots, which is what
// happened when large files were counted once per pass against a single total.
func TestProgressCountIsMonotonicAndSane(t *testing.T) {
	big := strings.Repeat("x", HeadSize+5000)
	s := newFixture(t, map[string]string{"a.bin": big, "b.bin": big})

	var counts []int
	_, err := Find(s, Options{MinSize: -1, Progress: func(read int) {
		counts = append(counts, read)
	}})
	if err != nil {
		t.Fatalf("finding duplicates: %v", err)
	}
	if len(counts) == 0 {
		t.Fatal("want progress reported at least once")
	}
	for i := 1; i < len(counts); i++ {
		if counts[i] <= counts[i-1] {
			t.Errorf("progress went backwards or stalled: %v", counts)
			break
		}
	}
	// Two files, each read twice (head then full), so four reads.
	if last := counts[len(counts)-1]; last != 4 {
		t.Errorf("want 4 reads for 2 large duplicates, got %d", last)
	}
}

// Reading in parallel must not change which files are grouped, nor the order
// groups come back in.
func TestFindIsDeterministicAcrossWorkerCounts(t *testing.T) {
	content := strings.Repeat("z", 5000)
	other := strings.Repeat("y", 5000)
	files := map[string]string{}
	for i := 0; i < 8; i++ {
		files[fmt.Sprintf("a%d.bin", i)] = content
		files[fmt.Sprintf("b%d.bin", i)] = other
	}
	s := newFixture(t, files)

	var reference []string
	for _, workers := range []int{1, 2, 16, 64} {
		result, err := Find(s, Options{MinSize: -1, Workers: workers})
		if err != nil {
			t.Fatalf("finding duplicates with %d workers: %v", workers, err)
		}
		var shape []string
		for _, group := range result.Groups {
			shape = append(shape, strings.Join(groupNames(group), "+"))
		}
		if reference == nil {
			reference = shape
			continue
		}
		if strings.Join(shape, "|") != strings.Join(reference, "|") {
			t.Errorf("%d workers changed the result:\n want %v\n  got %v",
				workers, reference, shape)
		}
	}
}
