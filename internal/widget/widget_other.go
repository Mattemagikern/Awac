//go:build !linux || nowidget

package widget

import (
	"context"
	"errors"
	"runtime"

	"github.com/Mattemagikern/awac/internal/api"
)

func Run(ctx context.Context, client *api.Client, cfgPath string) error {
	if runtime.GOOS == "linux" {
		return errors.New("this awac was built without the widget (nowidget tag); install the GTK 3 and gtk-layer-shell development packages and re-run ./install.sh")
	}
	return errors.New("the awac widget is only supported on Linux (Wayland with layer-shell)")
}
