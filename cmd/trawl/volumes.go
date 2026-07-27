package main

import (
	"fmt"
	"os"
	"time"

	"trawl/internal/volume"
)

// volumeKinds are the values accepted for --kind. The kind chooses how much
// parallelism a scan defaults to; it is not autodetected because there is no
// portable way to ask "is this path a network mount?" without per-OS code, and
// the person mounting the share already knows.
var volumeKinds = []string{"local", "nfs", "smb", "other"}

func runAdd(args []string) error {
	cmd := findCommand("add")
	fs, dbPath := newFlagSet(cmd)
	label := fs.String("label", "", "short name to refer to this volume by (required)")
	kind := fs.String("kind", "other", "one of: local, nfs, smb, other")
	paths, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(paths) != 1 {
		fs.Usage()
		return fmt.Errorf("expected one path, got %d", len(paths))
	}
	if *label == "" {
		return fmt.Errorf("--label is required")
	}
	if !validKind(*kind) {
		return fmt.Errorf("--kind must be one of %v", volumeKinds)
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	v, err := volume.Register(s, paths[0], *label, *kind)
	if err != nil {
		return err
	}

	// Register adopts an existing volume when the path already carries a marker,
	// in which case the label the user just typed was ignored.
	if v.Label != *label {
		fmt.Printf("this share is already registered as %q; recorded its location on this machine\n", v.Label)
		return nil
	}

	fmt.Printf("registered %q (%s)\nnext: trawl index %s\n", v.Label, v.Kind, v.Label)
	return nil
}

func runVolumes(args []string) error {
	cmd := findCommand("volumes")
	fs, dbPath := newFlagSet(cmd)
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	volumes, err := s.ListVolumes()
	if err != nil {
		return err
	}
	if len(volumes) == 0 {
		fmt.Println("no volumes registered yet — try: trawl add <path> --label <name>")
		return nil
	}

	stats, err := s.StatsByVolume()
	if err != nil {
		return err
	}

	// Unlike search, this command does probe, since reporting reachability is the
	// point of it. Each unreachable share costs up to volume.ProbeTimeout, so
	// probe once and reuse the answer for both the table and the notes below.
	located := make([]volume.Located, 0, len(volumes))
	for _, v := range volumes {
		where, err := volume.Locate(s, v)
		if err != nil {
			return err
		}
		located = append(located, where)
	}

	now := time.Now()
	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, "LABEL\tKIND\tSTATUS\tFILES\tSIZE\tLAST SCAN\tPATH")

	for _, where := range located {
		v := where.Volume

		status := "online"
		if !where.Online {
			status = "offline"
		}
		path := where.MountPath
		if path == "" {
			path = "(not mounted here)"
		}

		st := stats[v.ID]
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			v.Label, v.Kind, status,
			formatCount(st.Files), formatSize(st.Bytes),
			formatWhen(v.LastCleanScan, now), path)
	}
	if err := w.Flush(); err != nil {
		return err
	}

	// Explain any offline volume, since "offline" alone does not say whether the
	// share is unplugged, renamed, or now holding something else entirely.
	for _, where := range located {
		if !where.Online {
			fmt.Printf("\n%s: %s\n", where.Volume.Label, where.Problem)
		}
	}
	return nil
}

func runRemove(args []string) error {
	cmd := findCommand("remove")
	fs, dbPath := newFlagSet(cmd)
	force := fs.Bool("force", false, "do not ask for confirmation")
	labels, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(labels) != 1 {
		fs.Usage()
		return fmt.Errorf("expected one volume label, got %d", len(labels))
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	label := labels[0]
	v, err := s.VolumeByLabel(label)
	if err != nil {
		return err
	}
	stats, err := s.StatsByVolume()
	if err != nil {
		return err
	}
	st := stats[v.ID]

	// Removing a volume discards the index for a share that may be offline and
	// cannot simply be rescanned, so confirm unless told not to.
	if !*force {
		fmt.Printf("Remove volume %q and forget %s indexed entries?\n",
			v.Label, formatCount(st.Files+st.Dirs))
		fmt.Print("The files themselves are not touched. Type the label to confirm: ")

		var typed string
		if _, err := fmt.Scanln(&typed); err != nil || typed != label {
			return fmt.Errorf("cancelled")
		}
	}

	if err := s.DeleteVolume(v.ID); err != nil {
		return err
	}
	fmt.Printf("removed %q\n", label)
	fmt.Printf("the marker file %s is still on the share; delete it if you will not re-add it\n",
		volume.MarkerName)
	return nil
}

func validKind(kind string) bool {
	for _, known := range volumeKinds {
		if kind == known {
			return true
		}
	}
	return false
}
