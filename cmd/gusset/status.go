package main

import (
	"flag"
	"fmt"
	"time"

	"github.com/justinstimatze/gusset/internal/config"
)

// statusCmd reports what this machine is set to sync and what became of it, from
// the config and the records earlier runs left. It does not talk to a running
// sync: that prints its own progress and feeds the companion extension.
func statusCmd(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	profileDir := fs.String("profile", "", "Firefox profile dir (default: the active profile; or GUSSET_PROFILE)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	profDir, installed, err := localProfile(profileOverride(*profileDir))
	if err != nil {
		return err
	}
	local, err := openLocal(profDir, "")
	if err != nil {
		return err
	}

	if cfg.DeviceName != "" {
		fmt.Printf("this device: %s\n", cfg.DeviceName)
	}
	fmt.Printf("profile:     %s\n\n", profDir)
	if len(cfg.Allowlist) == 0 {
		fmt.Println("nothing is set to sync. `gusset doctor` lists your extensions; `gusset allow <id>` adds one.")
		return nil
	}
	pl := buildPolicy(cfg, "", "")
	for _, id := range cfg.Allowlist {
		fmt.Println(id)
		if d := pl.Evaluate(id); !d.Allowed {
			fmt.Printf("  not syncing:   %s\n", d.Reason)
			continue
		}
		if installed[id] == "" {
			fmt.Println("  not syncing:   not installed in this profile")
			continue
		}
		rec, err := local.Ledger.Get(id)
		if err != nil {
			return err
		}
		switch {
		case rec == nil:
			fmt.Println("  last synced:   never")
		case rec.Synced == 0:
			fmt.Printf("  last changed:  %s\n  last synced:   not seen from here yet\n", when(rec.Changed))
		default:
			fmt.Printf("  last changed:  %s\n  last synced:   %s\n", when(rec.Changed), when(rec.Synced))
		}
		kept, err := local.Backups.List(id)
		if err != nil {
			return err
		}
		if len(kept) > 0 {
			fmt.Printf("  backups:       %d, newest %s (`gusset restore`)\n", len(kept), when(kept[0].Time.Unix()))
		}
	}
	fmt.Println("\n\"last changed\" is as of the last `gusset sync` on this machine.")
	return nil
}

func when(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02 15:04") }
