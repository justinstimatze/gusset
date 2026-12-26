package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/justinstimatze/gusset/internal/backup"
	"github.com/justinstimatze/gusset/internal/ffctl"
	"github.com/justinstimatze/gusset/internal/store"
)

// restoreCmd lists the settings that earlier syncs replaced, or puts one back.
func restoreCmd(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	profileDir := fs.String("profile", "", "Firefox profile dir (default: the active profile; or GUSSET_PROFILE)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: gusset restore                     list the backups\n"+
			"       gusset restore <extension-id> [backup]   put one back (default: the newest)")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 2 {
		fs.Usage()
		return errors.New("too many arguments (flags go before the extension id)")
	}
	profDir, _, err := localProfile(profileOverride(*profileDir))
	if err != nil {
		return err
	}
	workDir, err := os.MkdirTemp("", "gusset-restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(workDir) }()
	local, err := openLocal(profDir, workDir)
	if err != nil {
		return err
	}

	if fs.NArg() == 0 {
		return listBackups(local.Backups)
	}
	ext, want := fs.Arg(0), fs.Arg(1)
	kept, err := local.Backups.List(ext)
	if err != nil {
		return err
	}
	var from *backup.Entry
	for i := range kept {
		if want == "" || kept[i].Name == want {
			from = &kept[i]
			break
		}
	}
	if from == nil {
		return fmt.Errorf("no such backup of %s; `gusset restore` lists them", ext)
	}
	if _, err := ffctl.ClearStale(profDir); err != nil {
		fmt.Fprintf(os.Stderr, "lock check: %v\n", err)
	}
	name, err := local.Restore(ext, *from)
	if errors.Is(err, store.ErrProfileLocked) {
		return errors.New("close Firefox first, then run this again")
	}
	if err != nil {
		return err
	}
	fmt.Printf("✓ Restored %s to its settings from before the sync of %s.\n", ext, when(from.Time.Unix()))
	if name != "" {
		fmt.Printf("  To undo this: gusset restore %s %s\n", ext, name)
	}
	fmt.Println("  Start Firefox to load them. The next sync carries them to your other machines.")
	return nil
}

func listBackups(d backup.Dir) error {
	exts, err := d.Extensions()
	if err != nil {
		return err
	}
	if len(exts) == 0 {
		fmt.Println("no backups: no sync has replaced any settings in this profile.")
		return nil
	}
	fmt.Printf("Settings that syncs replaced, newest first (the last %d per extension are kept):\n", backup.Keep)
	for _, ext := range exts {
		kept, err := d.List(ext)
		if err != nil {
			return err
		}
		fmt.Printf("\n%s\n", ext)
		for _, e := range kept {
			fmt.Printf("  %s   replaced %s\n", e.Name, when(e.Time.Unix()))
		}
	}
	fmt.Println("\nPut one back with: gusset restore <extension-id> [backup]")
	return nil
}
