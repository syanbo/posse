package androiddevice

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"
)

func (d Device) Upload(ctx context.Context, source, dir string) error {
	f, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(source) || !f.Mode().IsRegular() || !validPath(dir) {
		return errors.New("invalid Android upload path")
	}
	target := path.Join(dir, filepath.Base(source))
	if !validPath(target) {
		return errors.New("invalid Android upload path")
	}
	var id [12]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	tmp := path.Join(dir, fmt.Sprintf(".posse-%x.part", id))
	// 失败、取消和同名目标均只清理本次上传的暂存文件。
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = d.run(clean, "shell", "rm", "-f", quote(tmp))
	}()
	if _, err = d.run(ctx, "push", source, tmp); err != nil {
		return err
	}
	const finish = `if [ -e "$2" ] || [ -L "$2" ]; then echo exists; elif mv -n "$1" "$2" && [ ! -e "$1" ]; then if [ -d "$2" ]; then rm -f "$2/${1##*/}"; exit 1; fi; echo moved; else exit 1; fi`
	out, err := d.run(ctx, "shell", "sh", "-c", quote(finish), "_", quote(tmp), quote(target))
	if err != nil {
		return err
	}
	if out == "exists\n" || out == "exists" {
		return errors.New("a file with this name already exists on Android")
	}
	if out != "moved\n" && out != "moved" {
		return errors.New("Android did not confirm the uploaded file")
	}
	return nil
}

func (d Device) Download(ctx context.Context, source, destination string) error {
	if !validPath(source) || source == "/" || !filepath.IsAbs(destination) {
		return errors.New("invalid Android download path")
	}
	before, err := os.Lstat(destination)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if before != nil && !before.Mode().IsRegular() {
		return errors.New("choose a regular local file as the download destination")
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".posse-download-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Close(); err != nil {
		return err
	}
	if _, err = d.run(ctx, "pull", source, name); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if before == nil {
		// 独占落盘到尚不存在的名字，确保并发新建的本机文件不会被覆盖，同时兼容不支持硬链接的卷。
		return moveNewDownload(name, destination)
	}
	current, err := os.Lstat(destination)
	if err != nil {
		return err
	}
	if !os.SameFile(before, current) || before.Size() != current.Size() || before.ModTime() != current.ModTime() {
		return errors.New("the local file changed during the Android download")
	}
	return os.Rename(name, destination)
}
