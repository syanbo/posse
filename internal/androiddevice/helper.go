package androiddevice

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"time"
)

//go:embed hotspothelper/classes.dex
var deviceHelper []byte

type deviceInput interface {
	DeviceInput(context.Context, string, []byte, ...string) ([]byte, error)
}

func (d Device) runHelper(ctx context.Context, class string, data []byte, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in, ok := d.Bridge.(deviceInput)
	if !ok || d.Serial == "" {
		return nil, errors.New("Android device helper is unavailable")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	file := fmt.Sprintf("/data/local/tmp/posse-device-%x.dex", nonce)
	defer func() {
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		_, _ = d.run(clean, "shell", "rm", "-f", file)
	}()
	if _, err := in.DeviceInput(ctx, d.Serial, deviceHelper, "shell", "-T", "umask 077 && set -C && cat > "+file+" && chmod 400 "+file); err != nil {
		return nil, err
	}
	cmd := []string{"shell", "-T", "CLASSPATH=" + file, "app_process", "/", "com.posse.device." + class}
	return in.DeviceInput(ctx, d.Serial, data, append(cmd, args...)...)
}
