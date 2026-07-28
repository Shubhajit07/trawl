# trawl

Index filesystems — NAS shares, external drives, local disks — and search them by
name, **including while they are unplugged**.

Built for network storage. Spotlight and `mdfind` already index your local disk
better than this ever will; what they will not do is remember what was on the NAS
you disconnected last week, survive a share being remounted somewhere else, or let
you ask "which 50 files over 1GB have I not touched in a year?"

```
$ trawl find heat
SIZE   MODIFIED  VOLUME  PATH
8.1G   2d ago    media   /Volumes/media/movies/action/Heat.1995.2160p.mkv
1.4G   3y ago    archive movies/heat-of-the-night.mkv  (volume not mounted here)
```

## Install

```sh
go install ./cmd/trawl
```

One static binary, no cgo. Works on macOS, Linux and Windows.

## Quick start

```sh
trawl doctor /Volumes/media                 # measure the share before trusting it
trawl add /Volumes/media --label media --kind smb
trawl index                                 # scan every registered volume
trawl find heat                              # search
```

## Commands

| Command | What it does |
|---|---|
| `trawl add <path> --label <name>` | register a directory or share as a volume |
| `trawl index [label...]` | scan volumes and bring the index up to date |
| `trawl find <query...>` | search indexed names |
| `trawl volumes` | list volumes and whether they are reachable now |
| `trawl remove <label>` | forget a volume and everything indexed from it |
| `trawl stat` | show what the index contains |
| `trawl dupes` | find files with identical contents |
| `trawl doctor <path>` | measure how a share behaves before indexing it |
| `trawl compact` | rebuild the search index and reclaim disk space |
| `trawl merge <index.db>` | merge another machine's index into this one |

Options may appear before or after the query: `trawl find heat --ext mkv` and
`trawl find --ext mkv heat` both work.

### Searching

```sh
trawl find heat                       # substring match on names, ranked
trawl find action heat                # several terms match anywhere in the path
trawl find hotfuzz                    # falls back to characters-in-order
trawl find --ext mkv --bigger 1G      # no query: filters only
trawl find --older 365d --bigger 1G   # big and untouched for a year
trawl find --volume media --dirs season

trawl find backup --limit 0            # every match, not just the first 20

trawl find backup --print0 | xargs -0 ls -l   # feed other tools
```

`--print0` and `--paths` emit only absolute paths. Results on volumes that are not
mounted here are omitted from those (with a count on stderr), because a path that
does not resolve is worse than no path.

`trawl find` exits non-zero when nothing matched, so it works in shell
conditionals the way `grep` does.

### Indexing

```sh
trawl index                       # every volume
trawl index media                 # just one
trawl index --workers 128         # more parallelism for a slow share
trawl index --deep                # re-check every file's size and mtime
trawl index --exclude node_modules --exclude '*.tmp'
```

The default excludes cover filesystem clutter only — `@eaDir`, `.DS_Store`,
`$RECYCLE.BIN`, `.Spotlight-V100`, `lost+found` and similar. Your own files are
never excluded by default, even `node_modules`; hiding things someone might search
for is worse than a slightly larger index.

Sizes are decimal throughout: `--bigger 1G` means 1,000,000,000 bytes, which is
also how sizes are displayed back. `--newer 7d` and `--older 90d` accept days,
hours and minutes.

### Duplicates

```sh
trawl dupes                       # files over 1MB, hashed in full
trawl dupes --min-size 0          # no minimum
trawl dupes --quick               # compare only the first 64KB
trawl dupes --workers 64          # more parallel reads for a slow share
```

Three passes, cheapest first: group by size (free, already indexed), hash the
first 64KB, then hash in full to confirm. Files are read in parallel, because on
a NAS each read is a round trip. `--quick` stops after the 64KB pass — faster, but
those results are *likely* rather than certainly identical, which is not a good
basis for deleting anything.

### Index size

`trawl stat` reports the index size and, more usefully, bytes per entry:

```
index: ~/Library/Application Support/trawl/index.db (1.1 GB)
       764 bytes per entry across 1,440,372 entries
```

Around 550 bytes per entry is normal. Well above that means space is being held
by deleted entries, and `trawl compact` will reclaim it:

```
$ trawl compact
done in 450ms: 34 MB -> 28 MB
reclaimed 6.2 MB (18%)
```

FTS5 keeps its search index in append-only segments: deleting a file writes a
tombstone rather than removing its terms, and every scan adds new segments. In
testing, replacing half the files in a tree grew the index by a quarter while the
number of entries stayed identical. Compaction is manual rather than automatic
because VACUUM rewrites the whole file — it needs its own size again in free disk
space, and takes roughly ten seconds per million entries. Worth running after a
large deletion, or occasionally from cron.

## How it works

Five decisions explain most of the code.

**Paths are stored relative to the volume root, always with `/` separators.** An
index built on Linux is readable on Windows, and a share keeps its contents in the
index after it is unmounted or remounted elsewhere. Absolute paths are rebuilt at
display time. All conversion lives in `internal/relpath`.

**A volume's identity is a UUID in a marker file at its root**
(`.trawl-volume`), not its mount path and not its device number. NFS and SMB
inode and device numbers are synthetic and change across mounts; macOS silently
remounts a share as `/Volumes/media-1` after a reconnect. The marker survives all
of that, and it is what lets two machines index the same share and merge the
results. A read-only share simply falls back to matching by path.

**Scanning walks one depth level at a time.** Every directory at the current depth
is read in parallel, and the subdirectories found become the next level. There is
no shared work queue and no condition variable, so there is nothing to deadlock.
The cost is one synchronisation point per level — around twenty for a real tree,
which is nothing beside network latency.

Parallelism defaults to 64 for network volumes and 8 for local ones. Reading a
directory over NFS costs a network round trip and almost no CPU, so the useful
level of concurrency is far above the core count.

**Incremental scans compare entry names, and treat directory timestamps as a
bonus.** A directory is taken on trust only if its modification time is unchanged
*and* its set of child names is identical. The name comparison is the half that
can be relied on: some NAS firmwares never update directory timestamps, and NFS
attribute caching can serve a stale one. Run `trawl doctor` to find out which
kind of filesystem you have.

**Deletions are only applied after a scan finishes cleanly.** Entries the scan did
not see are left alone, carrying an old generation number, until the whole volume
has been covered without error. If the NAS drops halfway through, you keep stale
entries that the next successful scan clears — rather than losing good records for
directories that were merely unreachable. An interrupted scan resumes where it
stopped.

## Things worth knowing

**Never put the index on the NAS.** SQLite's locking depends on POSIX advisory
locks that NFS and SMB implement incompletely or not at all, and the failure mode
is a corrupted database rather than an error. The index lives in your per-user
config directory. To combine machines, keep one index each and use
`trawl merge` — or set `TRAWL_DB` to point somewhere local.

**Hung mounts.** A hard-mounted NFS export whose server has died makes `stat`
block in an uninterruptible syscall that Go cannot cancel. trawl probes each
volume root with a 3-second timeout before scanning and skips it if there is no
answer, so one dead share does not hang everything. For read-only indexing, mount
with a soft timeout (`soft,timeo=50,retrans=2`) so the kernel gives up too.

**macOS needs Full Disk Access** to index `~/Library`, `~/Documents` and similar.
Without it those directories report permission denied. trawl counts them and
carries on rather than failing — but it also means files under a directory whose
permissions were revoked get dropped from the index, since it can no longer see
them.

**Windows indexes the same share faster than macOS or Linux.** Windows returns
file metadata as part of the directory listing, so `DirEntry.Info()` is free
(`os/dir_windows.go`: `func (de dirEntry) Info() (FileInfo, error) { return de.fs, nil }`).
On Unix it is a separate `lstat`, which over NFS is a separate round trip. The
client's attribute cache absorbs some of that, but not all.

**Symlinks are never followed**, so a share containing a link to its own parent
cannot trap the scanner. The link itself is indexed as an entry.

## Limitations

- **Names only, not contents.** No full-text search inside files. On a NAS that
  would mean reading every byte over the network.
- **A file edited in place, with no change to its name or its directory, is
  missed** by an incremental scan. Both change-detection signals look at names and
  directory timestamps, neither of which moves. Use `trawl index --deep`.
- **No live watching.** There is no reliable client-side change notification over
  NFS or SMB. Re-run `trawl index`; an unchanged volume rescans quickly.
- **Mount points are not auto-discovered.** You name the path once in
  `trawl add`. Parsing `/proc/self/mountinfo`, `getfsstat` and
  `GetLogicalDrives` is three platform-specific code paths to avoid typing a path.
- **Multi-term queries scan rather than use the index.** Only names are in the
  trigram index; a term like `action` in `action heat` names a directory. A second
  index over full paths would be several times larger, for the rarer case.

## Layout

```
cmd/trawl/          command line: one file per command group, no logic
internal/store/     the only package that speaks SQL; schema.sql is embedded
internal/volume/    volume identity, mount resolution, reachability probing
internal/scan/      the crawler
internal/search/    filters and ranking
internal/fuzzy/     the match scorer, standalone and independently testable
internal/dupes/     duplicate detection
internal/doctor/    filesystem measurement
internal/parallel/  the bounded worker pool that scanning and hashing share
internal/relpath/   every conversion between stored and native paths
```

Dependencies, all pure Go and all already required by the SQLite driver, so none
of them add to the binary:

- `modernc.org/sqlite` — no cgo, includes FTS5
- `github.com/dustin/go-humanize` — size and time formatting
- `github.com/mattn/go-isatty` — terminal detection, including mintty on Windows

```sh
go test ./...
```
