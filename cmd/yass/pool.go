package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const poolUsage = "usage: yass pool\n       yass pool set --browser <0-16>"

func poolSummary(st *protocol.PoolStatus) string {
	b := st.Browser
	if b.Size == 0 {
		return "Browser pool is off. Turn it on with: yass pool set --browser 2"
	}
	if !b.Snapshot {
		return fmt.Sprintf("Browser pool: 0 ready of %d. Run `yass setup --browser` once; the pool fills from that snapshot.", b.Size)
	}
	return fmt.Sprintf("Browser pool: %d ready of %d", b.Ready, b.Size)
}

func cmdPool(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] != "set" {
		return fmt.Errorf("%s", poolUsage)
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	if len(args) == 0 {
		st, err := tc.Pool(ctx, true)
		if err != nil {
			return err
		}
		fmt.Println(poolSummary(st))
		for _, e := range st.Browser.Sandboxes {
			mem := ""
			if e.MemoryMB > 0 {
				mem = fmt.Sprintf("  %.0f MB", e.MemoryMB)
			}
			fmt.Printf("  %s  %s%s\n", e.ID, e.Status, mem)
		}
		return nil
	}

	fs := flag.NewFlagSet("pool set", flag.ContinueOnError)
	browser := fs.Int("browser", -1, "browser sandboxes to keep ready (0 turns the pool off)")
	wait := fs.Duration("wait", 2*time.Minute, "how long to wait for the pool to fill")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *browser < 0 || *browser > protocol.PoolMaxSize {
		return fmt.Errorf("%s", poolUsage)
	}
	st, err := tc.SetPool(ctx, *browser)
	if err != nil {
		return err
	}
	if *browser == 0 {
		fmt.Println("✓ Browser pool is off")
		return nil
	}
	if !st.Browser.Snapshot {
		fmt.Println(poolSummary(st))
		return nil
	}
	deadline := time.Now().Add(*wait)
	for st.Browser.Ready < *browser && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if st, err = tc.Pool(ctx, false); err != nil {
			return err
		}
	}
	if st.Browser.Ready < *browser {
		fmt.Printf("%s (still filling; check with `yass pool`)\n", poolSummary(st))
		return nil
	}
	fmt.Printf("✓ %s\n", poolSummary(st))
	return nil
}
