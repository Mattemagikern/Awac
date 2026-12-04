package desktop

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"runtime"

	"github.com/Mattemagikern/awac/internal/api"
)

func Open(target string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, target)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("couldn't open %s: %w", target, err)
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("%s %s: %v", name, target, err)
		}
	}()
	return nil
}

func OpenItem(ctx context.Context, c *api.Client, it api.Item, markRead bool) error {
	if err := Open(it.URL); err != nil {
		return err
	}
	if !markRead {
		return nil
	}
	_, err := c.Read(ctx, it.Key)
	return err
}
