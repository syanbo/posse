package androidmirror

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"
)

// 镜像运行时服务可能已经删除自身。用单独暂存名枚举应用，不抢占现有画面与控制通道。
func (c Client) LauncherList(ctx context.Context, serial string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkServer(c.ServerPath); err != nil {
		return "", err
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	remote := fmt.Sprintf("/data/local/tmp/posse-apps-%x.jar", id)
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = c.DeviceCommand(clean, serial, "shell", "rm", "-f", remote)
	}()
	if _, err := c.DeviceCommand(ctx, serial, "push", c.ServerPath, remote); err != nil {
		return "", err
	}
	return c.DeviceCommand(ctx, serial, "shell", "CLASSPATH="+remote, "app_process", "/", "com.genymobile.scrcpy.Server", "4.1", "list_apps=true", "cleanup=false")
}
