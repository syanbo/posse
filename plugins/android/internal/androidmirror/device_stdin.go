package androidmirror

import (
	"bytes"
	"context"
	"errors"
)

// DeviceInput 将可能含凭据的载荷交给标准输入，只向调用方返回 stdout。
func (c Client) DeviceInput(ctx context.Context, serial string, data []byte, args ...string) ([]byte, error) {
	if serial == "" {
		return nil, errors.New("select an Android device")
	}
	cmd, err := c.command(ctx, ctx, append([]string{"-s", serial}, args...)...)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(data)
	result, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Android device helper command failed")
	}
	return result, nil
}
