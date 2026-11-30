package mobile

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"

	"posse/internal/deskrelay"
	"posse/internal/errtext"
)

// Device 是一个配对码换来的设备 token。LastSeen 为零表示二维码已生成、还没有手机用它连上来。
// 同一台手机每扫一次码就多一个 token（重新扫码、远程和局域网各存一份），Posse 客户端连上后报上
// 自己的安装 ID（Phone），列表按它合成一台手机；旧版客户端不报，一个 token 算一台。
type Device struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Token    string    `json:"token,omitempty"`
	Phone    string    `json:"phone,omitempty"`
	PairedAt time.Time `json:"pairedAt"`
	LastSeen time.Time `json:"lastSeen,omitzero"`
	// RelayToken 是这台手机经 UDP 中转连 QUIC 用的令牌（hex），第一次用到时生成。存盘是为了常驻进程
	// 重启、交接后不变：手机记着它，冷启动直接经中转拨号，不用先连 WebSocket
	RelayToken string `json:"relayToken,omitempty"`
	// Dedicated 标记一次性直连配对票据（与桌面静态二维码 pending 槽隔离），带 ExpiresAt TTL，首次认证成功后转正并清零。
	Dedicated bool      `json:"dedicated,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// 以下只在列表里给出，不存盘：合进来的 token 个数，和是否有连接开着
	Links  int  `json:"links,omitempty"`
	Online bool `json:"online,omitempty"`
}

const (
	dedicatedTicketTTL  = 10 * time.Minute
	maxDedicatedTickets = 8
)

// state 是 $POSSE_HOME/mobile.json：主机的长期密钥对和配对过的手机。手机把公钥记为这台主机的身份，
// 换密钥等于所有手机都要重新配对。
type state struct {
	PublicKey string   `json:"publicKey"`
	SecretKey string   `json:"secretKey"`
	Devices   []Device `json:"devices"`
	// Push 是手机的推送注册（push.go），一台手机一条
	Push []PushTarget `json:"push,omitempty"`
}

type pairing struct {
	path           string
	mu             sync.Mutex
	st             state
	pub            [32]byte
	priv           [32]byte
	closed         bool
	issuing        map[string]bool
	staged         map[string]Device
	revokedTickets map[string]bool
}

var (
	errPairingClosed          = errors.New("mobile service is shutting down")
	errTooManyPairingInFlight = errors.New("too many pairing requests in progress; retry shortly")
)

func openPairing(home string) (*pairing, error) {
	p := &pairing{
		path:           filepath.Join(home, "mobile.json"),
		issuing:        map[string]bool{},
		staged:         map[string]Device{},
		revokedTickets: map[string]bool{},
	}
	if err := p.loadLocked(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *pairing) loadLocked() error {
	var st state
	b, err := os.ReadFile(p.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &st); err != nil {
			return fmt.Errorf("%s: %w", p.path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	pub, ok1 := decode32(st.PublicKey)
	priv, ok2 := decode32(st.SecretKey)
	if !ok1 || !ok2 {
		pk, sk, err := box.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		pub, priv = *pk, *sk
		st = state{PublicKey: b64(pub), SecretKey: b64(priv)}
		if err := p.commitStateLocked(st); err != nil {
			return err
		}
	}
	p.st = st
	p.pub, p.priv = pub, priv
	return nil
}

// reload 在交接拿到 possed.lock 后重新载入磁盘最终状态，避免覆盖旧进程退出前完成的转正或撤销。
func (p *pairing) reload() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	return p.loadLocked()
}

// close 阻止关停后的延迟写盘（如清扫协程在关闭瞬间越过边界）。
func (p *pairing) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

func b64(b [32]byte) string { return base64.StdEncoding.EncodeToString(b[:]) }

// save 在持有 mu 时提交当前内存快照到磁盘并同步清理已撤销的未落盘票据。
func (p *pairing) save() error {
	return p.commitStateLocked(p.st)
}

func (p *pairing) saveState(st state) error {
	return p.commitStateLocked(st)
}

// commitStateLocked 在持有 p.mu 时先滤掉内存已撤销票据再原子写盘，落盘成功后用同一份已过滤快照更新内存并清空撤销表。
func (p *pairing) commitStateLocked(st state) error {
	if p.closed {
		return errPairingClosed
	}
	if len(p.revokedTickets) > 0 {
		clean := make([]Device, 0, len(st.Devices))
		for _, d := range st.Devices {
			if p.revokedTickets[d.ID] {
				continue
			}
			clean = append(clean, d)
		}
		st.Devices = clean
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	f, err := os.CreateTemp(filepath.Dir(p.path), ".mobile.json.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		os.Remove(tmp)
		return err
	}
	p.st = st
	if len(p.revokedTickets) > 0 {
		p.revokedTickets = map[string]bool{}
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func isExpiredDedicated(d Device, now time.Time) bool {
	return d.Dedicated && d.LastSeen.IsZero() && (d.ExpiresAt.IsZero() || !d.ExpiresAt.After(now))
}

func (p *pairing) isTicketRevokedLocked(id string) bool {
	return p.revokedTickets[id]
}

// pending 返回等待手机扫码的常规桌面设备（忽略 Dedicated 票据），没有就新建一条；
// rotate 时先原子写盘再切换内存，并返回旧设备 ID 供回收中转出口。
func (p *pairing) pending(rotate bool) (Device, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Device{}, "", errPairingClosed
	}
	i := slices.IndexFunc(p.st.Devices, func(d Device) bool { return !d.Dedicated && d.LastSeen.IsZero() })
	if i >= 0 && !rotate {
		return p.st.Devices[i], "", nil
	}
	var oldID string
	devs := slices.Clone(p.st.Devices)
	if i >= 0 {
		oldID = devs[i].ID
		devs = slices.Delete(devs, i, i+1)
	}
	d := Device{ID: newUUID(), Token: randHex(24), PairedAt: time.Now()}
	devs = append(devs, d)
	next := p.st
	next.Devices = devs
	if err := p.commitStateLocked(next); err != nil {
		return Device{}, "", err
	}
	return d, oldID, nil
}

// newDedicated 创建独立的一次性配对票据（不触碰常规桌面 pending 槽），清扫已过期与超限的非在途旧票据，
// 并将新票据记入 issuing 防止在途等待 ACK 期间被其他请求淘汰。
func (p *pairing) newDedicated(now time.Time, ttl time.Duration) (Device, []string, error) {
	if ttl <= 0 {
		ttl = dedicatedTicketTTL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Device{}, nil, errPairingClosed
	}
	var expired []string
	keep := make([]Device, 0, len(p.st.Devices)+1)
	var evictableIdx []int
	activeCount := 0
	for _, d := range p.st.Devices {
		if p.isTicketRevokedLocked(d.ID) {
			expired = append(expired, d.ID)
			continue
		}
		if d.Dedicated && d.LastSeen.IsZero() {
			if isExpiredDedicated(d, now) {
				expired = append(expired, d.ID)
				continue
			}
			activeCount++
			if !p.issuing[d.ID] {
				evictableIdx = append(evictableIdx, len(keep))
			}
		}
		keep = append(keep, d)
	}
	if over := activeCount - (maxDedicatedTickets - 1); over > 0 {
		if len(evictableIdx) < over {
			return Device{}, nil, errTooManyPairingInFlight
		}
		slices.SortFunc(evictableIdx, func(a, b int) int {
			return keep[a].PairedAt.Compare(keep[b].PairedAt)
		})
		drop := map[int]bool{}
		for _, idx := range evictableIdx[:over] {
			drop[idx] = true
			expired = append(expired, keep[idx].ID)
		}
		trimmed := make([]Device, 0, len(keep)-over+1)
		for i, d := range keep {
			if !drop[i] {
				trimmed = append(trimmed, d)
			}
		}
		keep = trimmed
	}
	d := Device{
		ID:        newUUID(),
		Token:     randHex(24),
		PairedAt:  now,
		Dedicated: true,
		ExpiresAt: now.Add(ttl),
	}
	keep = append(keep, d)
	next := p.st
	next.Devices = keep
	if err := p.commitStateLocked(next); err != nil {
		return Device{}, nil, err
	}
	p.issuing[d.ID] = true
	return d, expired, nil
}

// prepareDedicated 仅在内存中预留一条候选独立配对票据，不落盘、不淘汰已有票据；
// 待中转确认与路线检查通过后再由 commitDedicated 原子落盘并按上限淘汰旧票据，避免失败请求误伤已交付票据。
func (p *pairing) prepareDedicated(now time.Time, ttl time.Duration) (Device, error) {
	if ttl <= 0 {
		ttl = dedicatedTicketTTL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Device{}, errPairingClosed
	}
	for id, cand := range p.staged {
		if isExpiredDedicated(cand, now) {
			delete(p.staged, id)
		}
	}
	if len(p.staged) >= maxDedicatedTickets {
		return Device{}, errTooManyPairingInFlight
	}
	d := Device{
		ID:        newUUID(),
		Token:     randHex(24),
		PairedAt:  now,
		Dedicated: true,
		ExpiresAt: now.Add(ttl),
	}
	p.staged[d.ID] = d
	return d, nil
}

// abortDedicated 清理尚未提交的候选独立票据（若已提交则为空操作），不影响任何已持久化票据。
func (p *pairing) abortDedicated(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	delete(p.staged, id)
	p.mu.Unlock()
}

// commitDedicated 将已验证路由的候选独立票据原子写入 mobile.json，并在超上限时淘汰最旧的未认领票据。
func (p *pairing) commitDedicated(id string, now time.Time) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cand, ok := p.staged[id]
	delete(p.staged, id)
	if p.closed {
		return nil, errPairingClosed
	}
	if !ok || isExpiredDedicated(cand, now) {
		return nil, errors.New("pairing ticket expired before delivery; retry")
	}
	var expired []string
	keep := make([]Device, 0, len(p.st.Devices)+1)
	var evictableIdx []int
	activeCount := 0
	for _, d := range p.st.Devices {
		if p.isTicketRevokedLocked(d.ID) {
			expired = append(expired, d.ID)
			continue
		}
		if d.Dedicated && d.LastSeen.IsZero() {
			if isExpiredDedicated(d, now) {
				expired = append(expired, d.ID)
				continue
			}
			activeCount++
			if !p.issuing[d.ID] {
				evictableIdx = append(evictableIdx, len(keep))
			}
		}
		keep = append(keep, d)
	}
	if over := activeCount - (maxDedicatedTickets - 1); over > 0 {
		if len(evictableIdx) < over {
			return nil, errTooManyPairingInFlight
		}
		slices.SortFunc(evictableIdx, func(a, b int) int {
			return keep[a].PairedAt.Compare(keep[b].PairedAt)
		})
		drop := map[int]bool{}
		for _, idx := range evictableIdx[:over] {
			drop[idx] = true
			expired = append(expired, keep[idx].ID)
		}
		trimmed := make([]Device, 0, len(keep)-over+1)
		for i, d := range keep {
			if !drop[i] {
				trimmed = append(trimmed, d)
			}
		}
		keep = trimmed
	}
	keep = append(keep, cand)
	next := p.st
	next.Devices = keep
	if err := p.commitStateLocked(next); err != nil {
		return nil, err
	}
	return expired, nil
}

func (p *pairing) finishIssuing(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	delete(p.issuing, id)
	p.mu.Unlock()
}

func (p *pairing) isActiveTicket(id string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.isTicketRevokedLocked(id) {
		return false
	}
	return slices.ContainsFunc(p.st.Devices, func(d Device) bool {
		return d.ID == id && (!d.Dedicated || !isExpiredDedicated(d, now))
	})
}

// pruneExpiredDedicated 清扫已过期及超上限的未认领独立配对票据（跳过在途票据），返回被移除的设备 ID 供释放中转出口。
func (p *pairing) pruneExpiredDedicated(now time.Time) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	var expired []string
	keep := make([]Device, 0, len(p.st.Devices))
	var evictableIdx []int
	activeCount := 0
	for _, d := range p.st.Devices {
		if p.isTicketRevokedLocked(d.ID) {
			expired = append(expired, d.ID)
			continue
		}
		if d.Dedicated && d.LastSeen.IsZero() {
			if isExpiredDedicated(d, now) {
				expired = append(expired, d.ID)
				continue
			}
			activeCount++
			if !p.issuing[d.ID] {
				evictableIdx = append(evictableIdx, len(keep))
			}
		}
		keep = append(keep, d)
	}
	if over := activeCount - maxDedicatedTickets; over > 0 {
		if over > len(evictableIdx) {
			over = len(evictableIdx)
		}
		slices.SortFunc(evictableIdx, func(a, b int) int {
			return keep[a].PairedAt.Compare(keep[b].PairedAt)
		})
		drop := map[int]bool{}
		for _, idx := range evictableIdx[:over] {
			drop[idx] = true
			expired = append(expired, keep[idx].ID)
		}
		trimmed := make([]Device, 0, len(keep)-over)
		for i, d := range keep {
			if !drop[i] {
				trimmed = append(trimmed, d)
			}
		}
		keep = trimmed
	}
	if len(expired) == 0 {
		return nil
	}
	next := p.st
	next.Devices = keep
	if err := p.commitStateLocked(next); err != nil {
		log.Printf("mobile: prune expired tickets: %v", err)
		return nil
	}
	return expired
}

// deleteTicket 回滚尚未交付的独立配对票据；若写盘失败仍立即在内存中撤销，禁止后续认证与重开中转。
func (p *pairing) deleteTicket(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.issuing, id)
	i := slices.IndexFunc(p.st.Devices, func(d Device) bool { return d.ID == id && d.Dedicated && d.LastSeen.IsZero() })
	if i < 0 {
		return
	}
	p.revokedTickets[id] = true
	next := p.st
	next.Devices = slices.Delete(slices.Clone(p.st.Devices), i, i+1)
	if err := p.commitStateLocked(next); err != nil {
		log.Printf("mobile: rollback ticket %s: %v", id, err)
		return
	}
}

func (p *pairing) hasActiveDedicated(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.st.Devices, func(d Device) bool {
		return d.Dedicated && d.LastSeen.IsZero() && !p.isTicketRevokedLocked(d.ID) && !isExpiredDedicated(d, now)
	})
}

// auth 按 token 找设备并记下连接时间；首次认领必须先持久化成功才转正并放行，避免重启后丢失正式配对状态。
func (p *pairing) auth(token string) (Device, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Device{}, false
	}
	now := time.Now()
	for i := range p.st.Devices {
		d := p.st.Devices[i]
		if subtle.ConstantTimeCompare([]byte(d.Token), []byte(token)) != 1 {
			continue
		}
		if p.isTicketRevokedLocked(d.ID) || isExpiredDedicated(d, now) {
			return Device{}, false
		}
		first := d.LastSeen.IsZero()
		if first {
			d.PairedAt = now
			d.Dedicated = false
			d.ExpiresAt = time.Time{}
			d.LastSeen = now
			// 默认名字存下来给窗口和手机看，这时还不知道手机的语言，按用户在 Posse 里选的语言写
			d.Name = errtext.MessageIn(errtext.SystemLang(), "Phone") + " " + now.Format("01-02 15:04")
			next := p.st
			next.Devices = slices.Clone(p.st.Devices)
			next.Devices[i] = d
			if err := p.commitStateLocked(next); err != nil {
				log.Printf("mobile: persist first auth for %s: %v", d.ID, err)
				return Device{}, false
			}
			return d, true
		}
		needSave := now.Sub(d.LastSeen) > time.Hour
		d.LastSeen = now
		if needSave {
			next := p.st
			next.Devices = slices.Clone(p.st.Devices)
			next.Devices[i] = d
			if err := p.commitStateLocked(next); err != nil {
				p.st.Devices[i].LastSeen = now
			}
		} else {
			p.st.Devices[i].LastSeen = now
		}
		return d, true
	}
	return Device{}, false
}

// valid 检查 token 是否仍然有效：设备被移除或独立票据过期/撤销后，已经连着的手机下一个请求就会被拒。
func (p *pairing) valid(token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	return slices.ContainsFunc(p.st.Devices, func(d Device) bool {
		if subtle.ConstantTimeCompare([]byte(d.Token), []byte(token)) != 1 {
			return false
		}
		if p.isTicketRevokedLocked(d.ID) || isExpiredDedicated(d, now) {
			return false
		}
		return true
	})
}

// identify 记下 token 属于哪台手机（Posse 客户端的安装 ID）。held 是这台手机还存着的、
// 这台电脑发的全部 token：同一台手机不再存着的 token 是重新扫码换掉或在手机上删掉的，一并作废；
// 还没认领的旧 token 在 held 里就归到这台手机。held 为空时不清理。
func (p *pairing) identify(id, phone, name string, held []string) (removed []string) {
	if phone == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	holds := func(token string) bool {
		return slices.ContainsFunc(held, func(h string) bool {
			return subtle.ConstantTimeCompare([]byte(h), []byte(token)) == 1
		})
	}
	changed := false
	claim := func(d *Device) {
		if d.Phone != phone || name != "" && d.Name != name {
			d.Phone = phone
			if name != "" {
				d.Name = name
			}
			changed = true
		}
	}
	keep := p.st.Devices[:0]
	for i := range p.st.Devices {
		d := p.st.Devices[i]
		switch {
		case d.ID == id:
			claim(&d)
		case d.LastSeen.IsZero():
		case d.Phone == phone && len(held) > 0 && !holds(d.Token):
			removed = append(removed, d.ID)
			changed = true
			continue
		case d.Phone == phone:
			claim(&d)
		case d.Phone == "" && holds(d.Token):
			claim(&d)
		}
		keep = append(keep, d)
	}
	p.st.Devices = keep
	if changed {
		p.save()
	}
	return removed
}

func (p *pairing) device(id string) Device {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.st.Devices {
		if d.ID == id {
			return d
		}
	}
	return Device{}
}

// devices 列出配对过的手机：同一台手机的 token 合成一项，ID 取最近连过的那个，配对时间取最早的。
func (p *pairing) devices(online map[string]bool) []Device {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Device
	at := map[string]int{}
	for _, d := range p.st.Devices {
		if d.LastSeen.IsZero() {
			continue
		}
		d.Token, d.RelayToken = "", ""
		d.Online = online[d.ID]
		d.Links = 1
		i, ok := at[d.Phone]
		if d.Phone == "" || !ok {
			if d.Phone != "" {
				at[d.Phone] = len(out)
			}
			out = append(out, d)
			continue
		}
		g := &out[i]
		g.Links++
		g.Online = g.Online || d.Online
		if d.PairedAt.Before(g.PairedAt) {
			g.PairedAt = d.PairedAt
		}
		if d.LastSeen.After(g.LastSeen) {
			g.ID, g.Name, g.LastSeen = d.ID, d.Name, d.LastSeen
		}
	}
	return out
}

func (p *pairing) paired() bool { return len(p.devices(nil)) > 0 }

// relayDevices 是已经拿过中转令牌的有效设备（仅限正式已配对设备与未过期的独立配对票据）。
func (p *pairing) relayDevices() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	var out []string
	for _, d := range p.st.Devices {
		if d.RelayToken == "" || p.isTicketRevokedLocked(d.ID) {
			continue
		}
		if !d.LastSeen.IsZero() || (d.Dedicated && !isExpiredDedicated(d, now)) {
			out = append(out, d.ID)
		}
	}
	return out
}

// relayToken 返回这个设备的中转令牌，还没有就生成并先原子存盘再更新内存；写盘失败绝不对外发未持久化令牌。
func (p *pairing) relayToken(id string) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.isTicketRevokedLocked(id) {
		return nil
	}
	now := time.Now()
	if cand, ok := p.staged[id]; ok {
		if isExpiredDedicated(cand, now) {
			return nil
		}
		if b, err := hex.DecodeString(cand.RelayToken); err == nil && len(b) == deskrelay.TokenLen {
			return b
		}
		cand.RelayToken = randHex(deskrelay.TokenLen)
		p.staged[id] = cand
		b, _ := hex.DecodeString(cand.RelayToken)
		return b
	}
	for i := range p.st.Devices {
		d := p.st.Devices[i]
		if d.ID != id {
			continue
		}
		if isExpiredDedicated(d, now) {
			return nil
		}
		if b, err := hex.DecodeString(d.RelayToken); err == nil && len(b) == deskrelay.TokenLen {
			return b
		}
		d.RelayToken = randHex(deskrelay.TokenLen)
		next := p.st
		next.Devices = slices.Clone(p.st.Devices)
		next.Devices[i] = d
		if err := p.commitStateLocked(next); err != nil {
			log.Printf("mobile: save relay token: %v", err)
			return nil
		}
		b, _ := hex.DecodeString(d.RelayToken)
		return b
	}
	return nil
}

// remove 移除一台手机：报过安装 ID 的连同它的其他 token 一起移除。
// 先持久化新快照再更新内存状态，写盘失败时原状态保持不变并返回错误，避免重启后旧令牌恢复。
func (p *pairing) remove(id string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.st.Devices, func(d Device) bool { return d.ID == id })
	if i < 0 {
		return nil, nil
	}
	phone := p.st.Devices[i].Phone
	var removed []string
	next := state{
		PublicKey: p.st.PublicKey,
		SecretKey: p.st.SecretKey,
		Devices:   make([]Device, 0, len(p.st.Devices)),
	}
	for _, d := range p.st.Devices {
		if d.ID == id || phone != "" && d.Phone == phone {
			removed = append(removed, d.ID)
			continue
		}
		next.Devices = append(next.Devices, d)
	}
	for _, t := range p.st.Push {
		if slices.ContainsFunc(next.Devices, func(d Device) bool { return d.Phone == t.Phone }) {
			next.Push = append(next.Push, t)
		}
	}
	if err := p.commitStateLocked(next); err != nil {
		return nil, err
	}
	return removed, nil
}

// offerCode 是二维码里 orca://pair?code= 后面的部分（前缀和字段沿用 Orca 协议的配对码），base64url 不补位。
// endpoints 是手机并发握手用的地址列表，主 endpoint 放在第一位。
func offerCode(endpoint string, endpoints []string, token string, pub [32]byte, deviceID string) string {
	b, _ := json.Marshal(map[string]any{
		"v": 2, "endpoint": endpoint, "endpoints": uniqueEndpoints(endpoint, endpoints),
		"deviceToken": token, "publicKeyB64": b64(pub),
		"pairedDeviceId": deviceID, "scope": "mobile",
	})
	return base64.RawURLEncoding.EncodeToString(b)
}

// uniqueEndpoints 把主地址放在最前，去掉空串和重复。
func uniqueEndpoints(primary string, extra []string) []string {
	out := make([]string, 0, 1+len(extra))
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(primary)
	for _, s := range extra {
		add(s)
	}
	return out
}

var errAddress = errors.New("address must be a host, host:port, IP, or http(s)/ws(s) URL")

// ResolveEndpoint 照 Orca 桌面端（src/main/runtime/pairing-endpoint.ts）把地址换成配对码里的 endpoint：
// 带 :// 的是整条 URL，http、https 换成 ws、wss，路径保留，给隧道、反向代理用；
// 否则是主机或 主机:端口，端口缺省用本机监听的 port。
func ResolveEndpoint(addr string, port int) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" || strings.ContainsFunc(addr, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", errAddress
	}
	if strings.Contains(addr, "://") {
		u, err := url.Parse(addr)
		if err != nil {
			return "", errAddress
		}
		switch u.Scheme = strings.ToLower(u.Scheme); u.Scheme {
		case "http":
			u.Scheme = "ws"
		case "https":
			u.Scheme = "wss"
		}
		if u.Scheme != "ws" && u.Scheme != "wss" || u.Hostname() == "" || u.User != nil ||
			u.Fragment != "" || u.Port() == "0" || wildcardHost(u.Hostname()) {
			return "", errAddress
		}
		if u.Path == "/" && u.RawQuery == "" {
			u.Path = ""
		}
		return u.String(), nil
	}
	host, p := addr, strconv.Itoa(port)
	if ip := net.ParseIP(addr); ip == nil && strings.Contains(addr, ":") || strings.HasPrefix(addr, "[") {
		h, pp, err := net.SplitHostPort(addr)
		if err != nil {
			return "", errAddress
		}
		host, p = h, pp
	}
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || strings.HasPrefix(p, "0") {
		return "", errAddress
	}
	if host == "" || strings.ContainsAny(host, "/?#@[]") || wildcardHost(host) {
		return "", errAddress
	}
	return "ws://" + net.JoinHostPort(host, p), nil
}

func wildcardHost(h string) bool {
	h = strings.ToLower(strings.Trim(h, "[]"))
	return h == "*" || h == "0.0.0.0" || h == "::" || h == "::ffff:0:0"
}

// IsTailscale 报告 ip 是不是 Tailscale 的地址（100.64.0.0/10）。
func IsTailscale(ip string) bool {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	p := net.ParseIP(ip)
	return p != nil && cgnat.Contains(p)
}

// LocalEndpoints 列出手机可能连得上的本机 IPv4：Tailscale（100.64.0.0/10）在前，其余私有地址在后。
func LocalEndpoints() []string {
	ifaces, _ := net.Interfaces()
	var ts, lan []string
	seen := map[string]bool{}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	add := func(dst *[]string, ip string) {
		if seen[ip] {
			return
		}
		seen[ip] = true
		*dst = append(*dst, ip)
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		// 虚拟网卡（docker、vmnet、utun 之外的桥接等）上的地址手机连不到
		if strings.HasPrefix(ifc.Name, "bridge") || strings.HasPrefix(ifc.Name, "vmnet") || strings.HasPrefix(ifc.Name, "docker") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip := ipn.IP.To4()
			if cgnat.Contains(ip) {
				add(&ts, ip.String())
			} else if ip.IsPrivate() {
				add(&lan, ip.String())
			}
		}
	}
	return append(ts, lan...)
}
