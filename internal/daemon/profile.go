package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"strings"
	"unicode/utf8"

	"posse/internal/rpc"
	"posse/internal/userprofile"
	"posse/internal/winkfold"
)

// 个人资料：名字和头像跟着本机安装身份走（collab.json），本机所有机器人会话与配对手机共用这一份。

type profileInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
	Rev    int64  `json:"rev"`
}

// loadSelf 启动时如果本机已有身份文件，则加载指纹写入 store.Self（不自动创建新文件）。
func (d *Daemon) loadSelf() {
	if d.store == nil {
		return
	}
	if id, err := userprofile.Load(d.cfg.Home); err == nil && id.ID != "" {
		d.store.SetSelf(id.ID)
	}
}

// mine 报告某个成员或执行是否归属本机（局域网协作下线后，本地记录均归本机拥有）。
func (d *Daemon) mine(owner string) bool {
	return owner == "" || d.store == nil || owner == d.store.Self()
}

func notYours(name string) error {
	return rpc.Errorf(rpc.CodeConflict, "%s is owned by another installation", name)
}

// identity 读取或懒创建本机安装身份，并同步将自身指纹写入 store.Self。
func (d *Daemon) identity() (userprofile.Identity, error) {
	id, err := userprofile.LoadOrCreate(d.cfg.Home)
	if err != nil {
		return userprofile.Identity{}, rpc.Errorf(rpc.CodeInternal, "installation identity: %v", err)
	}
	if d.store != nil {
		d.store.SetSelf(id.ID)
	}
	return id, nil
}

func (d *Daemon) profileInfo(id userprofile.Identity) profileInfo {
	return profileInfo{ID: id.ID, Name: id.Name, Avatar: id.Avatar, Rev: id.ProfileRev}
}

func (d *Daemon) profileGet(ctx context.Context, raw json.RawMessage) (any, error) {
	id, err := userprofile.Load(d.cfg.Home)
	if errors.Is(err, fs.ErrNotExist) {
		return profileInfo{Name: userprofile.DefaultName()}, nil
	}
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "installation identity: %v", err)
	}
	return d.profileInfo(id), nil
}

// profileSet 改名字、头像。头像四选一：avatar（内置 wf: 引用）、path（本机文件，窗口和 CLI）、data（图片字节，手机）、
// remove；都不带就不动头像。
func (d *Daemon) profileSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Name   *string `json:"name"`
		Avatar string  `json:"avatar"`
		Path   string  `json:"path"`
		Data   []byte  `json:"data"`
		Remove bool    `json:"remove"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	cur, err := d.identity()
	if err != nil {
		return nil, err
	}
	var name, avatar *string
	if p.Name != nil {
		v := strings.TrimSpace(*p.Name)
		if v == "" || utf8.RuneCountInString(v) > 60 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "name must be 1-60 characters")
		}
		if v != cur.Name {
			name = &v
		}
	}
	refAvatar := strings.TrimSpace(p.Avatar)
	if refAvatar != "" && !p.Remove && !winkfold.ValidRef(refAvatar) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid built-in avatar")
	}
	src := p.Data
	if p.Path != "" {
		st, err := os.Stat(p.Path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > userprofile.MaxAvatarSource {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", userprofile.ErrBadAvatar)
		}
		if src, err = os.ReadFile(p.Path); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "read image: %v", err)
		}
	}
	var img []byte
	if len(src) > 0 && !p.Remove && refAvatar == "" {
		if img, err = userprofile.NormalizeAvatar(src); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
	}
	d.avatarMu.Lock()
	defer d.avatarMu.Unlock()
	switch {
	case p.Remove && cur.Avatar != "":
		avatar = new(string)
	case refAvatar != "":
		if refAvatar != cur.Avatar {
			avatar = &refAvatar
		}
	case img != nil:
		sha, err := userprofile.SaveAvatar(d.cfg.Home, img)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "save avatar: %v", err)
		}
		if sha != cur.Avatar {
			avatar = &sha
		}
	}
	if name == nil && avatar == nil {
		return d.profileInfo(cur), nil
	}
	id, err := userprofile.SetProfile(d.cfg.Home, name, avatar)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save profile: %v", err)
	}
	if avatar != nil {
		d.pruneAvatarsLocked()
	}
	d.taskNotify()
	return d.profileInfo(id), nil
}

// profileAvatar 给手机读头像（窗口直接读文件）。
func (d *Daemon) profileAvatar(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SHA string `json:"sha"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	b, err := userprofile.ReadAvatar(d.cfg.Home, p.SHA)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "avatar not found")
	}
	return map[string]any{"sha": p.SHA, "data": b}, nil
}

// pruneAvatars 在启动时清掉上次留下的、没人在用的个人头像与角色头像。
func (d *Daemon) pruneAvatars() {
	d.avatarMu.Lock()
	defer d.avatarMu.Unlock()
	d.pruneAvatarsLocked()
	d.pruneRoleAvatarsLocked()
}

// pruneAvatarsLocked 仅保留本机当前在用的个人头像，回收已替换掉的旧头像文件。调用方持有 avatarMu。
func (d *Daemon) pruneAvatarsLocked() {
	keep := map[string]bool{}
	id, err := userprofile.Load(d.cfg.Home)
	switch {
	case err == nil:
		if id.Avatar != "" {
			keep[id.Avatar] = true
		}
	case !errors.Is(err, fs.ErrNotExist):
		return
	}
	if err := userprofile.PruneAvatars(d.cfg.Home, keep); err != nil {
		log.Printf("prune avatars: %v", err)
	}
}
