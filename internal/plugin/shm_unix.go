//go:build unix

package plugin

import (
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	shmMagic       uint32 = 0x5053484D // "PSHM"
	shmVersion     uint32 = 1
	shmSlotCount   uint32 = 3
	shmHeaderSize         = 64
	shmMetaSize           = 32
	shmDataOffset         = 192 // 64 (header) + 3*32 (meta) = 160，向上对齐到 64 字节缓存行边界
	shmNoSlot      uint32 = 0xFFFFFFFF
	shmMaxCapacity uint32 = 64 << 20 // 单槽上限 64 MiB（防止恶意声明触发过大 mmap）
)

type shmHeader struct {
	magic        uint32
	version      uint32
	slotCount    uint32
	slotCapacity uint32
	latestSeq    uint64
	latestSlot   uint32
	readingSlot  uint32
	_            [32]byte
}

type shmSlotMeta struct {
	seq         uint64
	width       uint32
	height      uint32
	stride      uint32
	orientation uint32
	timestampNs int64
}

// SHMRing 是跨进程三缓冲匿名共享内存帧环。
// 创建后立即 unlink 磁盘路径并通过 SCM_RIGHTS 传递 FD，崩溃零残留。
type SHMRing struct {
	mu           sync.Mutex
	file         *os.File
	data         []byte
	slotCapacity uint32
	writeSeq     uint64
	closed       bool
}

// CreateSHMRing 在 tempDir（空则系统临时目录）创建匿名三缓冲 SHM 并立即 unlink。
func CreateSHMRing(tempDir string, slotCapacity int) (*SHMRing, error) {
	ring, path, err := CreateSHMRingAt(tempDir, slotCapacity)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	return ring, nil
}

// CreateSHMRingAt 创建并初始化三缓冲 SHM 文件但暂不 unlink，返回路径供插件打开后立即由调用方 os.Remove 匿名化。
func CreateSHMRingAt(tempDir string, slotCapacity int) (*SHMRing, string, error) {
	if slotCapacity <= 0 || uint32(slotCapacity) > shmMaxCapacity {
		return nil, "", fmt.Errorf("invalid shm slot capacity %d", slotCapacity)
	}
	if tempDir != "" {
		if err := os.MkdirAll(tempDir, 0o700); err != nil {
			return nil, "", err
		}
	}
	f, err := os.CreateTemp(tempDir, "posse-shm-*")
	if err != nil {
		return nil, "", fmt.Errorf("create shm temp file: %w", err)
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		_ = os.Remove(path)
		return nil, "", fmt.Errorf("chmod shm file: %w", err)
	}
	total := int64(shmDataOffset) + int64(shmSlotCount)*int64(slotCapacity)
	if err := f.Truncate(total); err != nil {
		f.Close()
		_ = os.Remove(path)
		return nil, "", fmt.Errorf("truncate shm file: %w", err)
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, int(total), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		f.Close()
		_ = os.Remove(path)
		return nil, "", fmt.Errorf("mmap shm: %w", err)
	}
	ring := &SHMRing{
		file:         f,
		data:         mem,
		slotCapacity: uint32(slotCapacity),
	}
	hdr := ring.header()
	hdr.magic = shmMagic
	hdr.version = shmVersion
	hdr.slotCount = shmSlotCount
	hdr.slotCapacity = uint32(slotCapacity)
	atomic.StoreUint64(&hdr.latestSeq, 0)
	atomic.StoreUint32(&hdr.latestSlot, 0)
	atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
	for i := uint32(0); i < shmSlotCount; i++ {
		atomic.StoreUint64(&ring.slotMeta(i).seq, 0)
	}
	return ring, path, nil
}

// OpenSHMRingByPath 按路径打开并映射宿主创建的 SHM 文件（插件侧调用，随后宿主立刻 unlink 路径）。
func OpenSHMRingByPath(path string) (*SHMRing, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open shm path: %w", err)
	}
	return OpenSHMRingFromFile(f)
}

// OpenSHMRingFromFile 通过 SCM_RIGHTS 收到的文件描述符映射已有 SHM 帧环。
// 调用成功后 ring 接管 f 的关闭权。
func OpenSHMRingFromFile(f *os.File) (*SHMRing, error) {
	if f == nil {
		return nil, errors.New("nil shm file")
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("stat shm fd: %w", err)
	}
	if fi.Size() < shmDataOffset {
		f.Close()
		return nil, fmt.Errorf("shm file too small (%d bytes)", fi.Size())
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, int(fi.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("mmap shm fd: %w", err)
	}
	ring := &SHMRing{file: f, data: mem}
	hdr := ring.header()
	if hdr.magic != shmMagic || hdr.version != shmVersion || hdr.slotCount != shmSlotCount {
		_ = unix.Munmap(mem)
		f.Close()
		return nil, fmt.Errorf("invalid shm header (magic=%#x version=%d slots=%d)", hdr.magic, hdr.version, hdr.slotCount)
	}
	if hdr.slotCapacity == 0 || hdr.slotCapacity > shmMaxCapacity {
		_ = unix.Munmap(mem)
		f.Close()
		return nil, fmt.Errorf("invalid shm slot capacity %d", hdr.slotCapacity)
	}
	wantSize := int64(shmDataOffset) + int64(shmSlotCount)*int64(hdr.slotCapacity)
	if fi.Size() < wantSize {
		_ = unix.Munmap(mem)
		f.Close()
		return nil, fmt.Errorf("shm file truncated (%d < %d)", fi.Size(), wantSize)
	}
	ring.slotCapacity = hdr.slotCapacity
	return ring, nil
}

// File 返回底层匿名文件，供 SendFD 通过 SCM_RIGHTS 传递给对端进程。
func (r *SHMRing) File() *os.File { return r.file }

// SlotCapacity 返回单帧槽位字节容量。
func (r *SHMRing) SlotCapacity() int { return int(r.slotCapacity) }

// MappedBytes 返回共享内存帧环当前映射的总字节数（含三缓冲槽）。
func (r *SHMRing) MappedBytes() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0
	}
	return uint64(len(r.data))
}

// Close 解除映射并关闭底层 FD。
func (r *SHMRing) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	var err1, err2 error
	if r.data != nil {
		err1 = unix.Munmap(r.data)
		r.data = nil
	}
	if r.file != nil {
		err2 = r.file.Close()
		r.file = nil
	}
	return errors.Join(err1, err2)
}

func (r *SHMRing) header() *shmHeader {
	return (*shmHeader)(unsafe.Pointer(&r.data[0]))
}

func (r *SHMRing) slotMeta(idx uint32) *shmSlotMeta {
	off := shmHeaderSize + int(idx)*shmMetaSize
	return (*shmSlotMeta)(unsafe.Pointer(&r.data[off]))
}

func (r *SHMRing) slotBytes(idx uint32) []byte {
	off := shmDataOffset + int(idx)*int(r.slotCapacity)
	return r.data[off : off+int(r.slotCapacity)]
}

// WriteRGBA 将紧凑预乘 RGBA8888 像素（stride == width*4）写入空闲槽位并原子发布。
// 采用 Seqlock 奇偶写入态与双重读槽复核，消除写者与读者同槽 TOCTOU 竞态。
func (r *SHMRing) WriteRGBA(width, height, orientation int, timestampNs int64, pixels []byte) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.data == nil {
		return 0, errors.New("shm ring is closed")
	}
	if width <= 0 || height <= 0 {
		return 0, fmt.Errorf("invalid frame dimensions %dx%d", width, height)
	}
	stride := width * 4
	need := stride * height
	if len(pixels) != need {
		return 0, fmt.Errorf("rgba pixel length %d does not match %dx%dx4 (%d)", len(pixels), width, height, need)
	}
	if need > int(r.slotCapacity) {
		return 0, fmt.Errorf("frame size %d exceeds shm slot capacity %d", need, r.slotCapacity)
	}

	hdr := r.header()
	if r.writeSeq == 0 {
		r.writeSeq = atomic.LoadUint64(&hdr.latestSeq)
	}
	nextSeq := r.writeSeq + 2 // 始终为偶数；nextSeq-1 为奇数写入中状态
	latest := atomic.LoadUint32(&hdr.latestSlot)
	reading := atomic.LoadUint32(&hdr.readingSlot)
	w := pickFreeSlot(latest, reading)

	meta := r.slotMeta(w)
	atomic.StoreUint64(&meta.seq, nextSeq-1)
	// 复核是否与刚进入 readingSlot 的读者撞车；三缓冲下必有另一个既非 latest 又非 reading 的槽位。
	if curRead := atomic.LoadUint32(&hdr.readingSlot); curRead == w {
		atomic.StoreUint64(&meta.seq, 0)
		w = pickFreeSlot(latest, curRead)
		meta = r.slotMeta(w)
		atomic.StoreUint64(&meta.seq, nextSeq-1)
	}

	copy(r.slotBytes(w)[:need], pixels)
	meta.width = uint32(width)
	meta.height = uint32(height)
	meta.stride = uint32(stride)
	meta.orientation = packSlotOrientation(orientation, FrameFormatRGBA, YUVMatrixBT709, true)
	meta.timestampNs = timestampNs

	// 先发布槽位偶数 seq，再更新 latestSlot 与 latestSeq，确保读者复核一致。
	atomic.StoreUint64(&meta.seq, nextSeq)
	atomic.StoreUint32(&hdr.latestSlot, w)
	atomic.StoreUint64(&hdr.latestSeq, nextSeq)
	r.writeSeq = nextSeq
	return nextSeq, nil
}

// WriteNV12 将双平面 NV12（Y + 交错 CbCr）按紧致规范布局写入空闲槽位并原子发布。
// 槽内消除行填充且保证 UV stride = 2*((width+1)/2) 恒为偶数，满足 mygo Bitmap.UpdateYUV 断言。
func (r *SHMRing) WriteNV12(width, height, orientation int, matrix YUVMatrix, fullRange bool, timestampNs int64, yPlane []byte, yStride int, uvPlane []byte, uvStride int) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.data == nil {
		return 0, errors.New("shm ring is closed")
	}
	if width <= 0 || height <= 0 {
		return 0, fmt.Errorf("invalid frame dimensions %dx%d", width, height)
	}
	dstYStride, dstUVStride, yBytes, uvBytes, total := NV12Layout(width, height)
	ch := (height + 1) / 2
	if yStride < dstYStride || len(yPlane) < yStride*(height-1)+dstYStride {
		return 0, fmt.Errorf("invalid nv12 y plane: %dx%d stride=%d len=%d", width, height, yStride, len(yPlane))
	}
	if uvStride < dstUVStride || len(uvPlane) < uvStride*(ch-1)+dstUVStride {
		return 0, fmt.Errorf("invalid nv12 uv plane: %dx%d uvStride=%d len=%d", width, height, uvStride, len(uvPlane))
	}
	if total <= 0 || total > int(r.slotCapacity) {
		return 0, fmt.Errorf("nv12 frame size %d exceeds shm slot capacity %d", total, r.slotCapacity)
	}

	hdr := r.header()
	if r.writeSeq == 0 {
		r.writeSeq = atomic.LoadUint64(&hdr.latestSeq)
	}
	nextSeq := r.writeSeq + 2
	latest := atomic.LoadUint32(&hdr.latestSlot)
	reading := atomic.LoadUint32(&hdr.readingSlot)
	w := pickFreeSlot(latest, reading)

	meta := r.slotMeta(w)
	atomic.StoreUint64(&meta.seq, nextSeq-1)
	if curRead := atomic.LoadUint32(&hdr.readingSlot); curRead == w {
		atomic.StoreUint64(&meta.seq, 0)
		w = pickFreeSlot(latest, curRead)
		meta = r.slotMeta(w)
		atomic.StoreUint64(&meta.seq, nextSeq-1)
	}

	slot := r.slotBytes(w)
	if yStride == dstYStride {
		copy(slot[:yBytes], yPlane[:yBytes])
	} else {
		for row := 0; row < height; row++ {
			copy(slot[row*dstYStride:(row+1)*dstYStride], yPlane[row*yStride:row*yStride+dstYStride])
		}
	}
	uvDst := slot[yBytes : yBytes+uvBytes]
	if uvStride == dstUVStride {
		copy(uvDst, uvPlane[:uvBytes])
	} else {
		for row := 0; row < ch; row++ {
			copy(uvDst[row*dstUVStride:(row+1)*dstUVStride], uvPlane[row*uvStride:row*uvStride+dstUVStride])
		}
	}

	meta.width = uint32(width)
	meta.height = uint32(height)
	meta.stride = uint32(dstYStride)
	meta.orientation = packSlotOrientation(orientation, FrameFormatNV12, matrix, fullRange)
	meta.timestampNs = timestampNs

	atomic.StoreUint64(&meta.seq, nextSeq)
	atomic.StoreUint32(&hdr.latestSlot, w)
	atomic.StoreUint64(&hdr.latestSeq, nextSeq)
	r.writeSeq = nextSeq
	return nextSeq, nil
}

func pickFreeSlot(latest, reading uint32) uint32 {
	for i := uint32(0); i < shmSlotCount; i++ {
		if i != latest && i != reading {
			return i
		}
	}
	return (latest + 1) % shmSlotCount
}

// CopyLatest 在持住 readingSlot 期间将最新 RGBA 帧拷贝到调用方自有 Go 堆 *image.RGBA，
// 拷贝完成后立刻释放槽位，确保喂给 mygo ui.Bitmap 的像素永不指向 mmap 地址。
func (r *SHMRing) CopyLatest(dst *image.RGBA, lastSeq uint64) (*image.RGBA, FrameMeta, bool, error) {
	rgba, _, meta, ok, _, err := r.CopyLatestFrame(dst, nil, lastSeq)
	if err != nil {
		return dst, FrameMeta{}, false, err
	}
	if ok && meta.Format != FrameFormatRGBA {
		return dst, FrameMeta{}, false, fmt.Errorf("unexpected shm pixel format %d for RGBA reader", meta.Format)
	}
	return rgba, meta, ok, nil
}

// CopyLatestFrame 在持住 readingSlot 期间按槽位像素格式将最新帧拷贝到调用方自有 Go 堆缓冲（RGBA 或 NV12）。
// 若存在更新序列号但 4 次 Seqlock 均被并发写打断，返回 ok=false, contested=true 供调用方补排重试，避免静止丢末帧。
func (r *SHMRing) CopyLatestFrame(dstRGBA *image.RGBA, dstNV12 *NV12Frame, lastSeq uint64) (rgba *image.RGBA, nv12 *NV12Frame, meta FrameMeta, ok bool, contested bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.data == nil {
		return dstRGBA, dstNV12, FrameMeta{}, false, false, errors.New("shm ring is closed")
	}
	hdr := r.header()
	latestSeq := atomic.LoadUint64(&hdr.latestSeq)
	if latestSeq == 0 || latestSeq == lastSeq {
		return dstRGBA, dstNV12, FrameMeta{}, false, false, nil
	}

	for attempt := 0; attempt < 4; attempt++ {
		s := atomic.LoadUint32(&hdr.latestSlot)
		if s >= shmSlotCount {
			return dstRGBA, dstNV12, FrameMeta{}, false, false, fmt.Errorf("corrupt shm latestSlot %d", s)
		}
		atomic.StoreUint32(&hdr.readingSlot, s)

		sm := r.slotMeta(s)
		seqBefore := atomic.LoadUint64(&sm.seq)
		if seqBefore == 0 || seqBefore%2 != 0 || seqBefore == lastSeq {
			atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
			continue
		}
		w := int(sm.width)
		h := int(sm.height)
		stride := int(sm.stride)
		orient, format, matrix, fullRange := unpackSlotOrientation(sm.orientation)
		ts := sm.timestampNs

		switch format {
		case FrameFormatRGBA:
			need := stride * h
			if w <= 0 || h <= 0 || stride != w*4 || need <= 0 || need > int(r.slotCapacity) {
				atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
				return dstRGBA, dstNV12, FrameMeta{}, false, false, fmt.Errorf("invalid shm frame metadata %dx%d stride=%d", w, h, stride)
			}
			if dstRGBA == nil || dstRGBA.Bounds().Dx() != w || dstRGBA.Bounds().Dy() != h || dstRGBA.Stride != stride {
				dstRGBA = image.NewRGBA(image.Rect(0, 0, w, h))
			}
			copy(dstRGBA.Pix[:need], r.slotBytes(s)[:need])

		case FrameFormatNV12:
			dstYStride, dstUVStride, _, _, total := NV12Layout(w, h)
			if w <= 0 || h <= 0 || stride != dstYStride || total <= 0 || total > int(r.slotCapacity) {
				atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
				return dstRGBA, dstNV12, FrameMeta{}, false, false, fmt.Errorf("invalid shm nv12 metadata %dx%d stride=%d", w, h, stride)
			}
			if dstNV12 == nil {
				dstNV12 = &NV12Frame{}
			}
			if cap(dstNV12.Data) < total {
				dstNV12.Data = make([]byte, total)
			} else {
				dstNV12.Data = dstNV12.Data[:total]
			}
			copy(dstNV12.Data, r.slotBytes(s)[:total])
			dstNV12.Width = w
			dstNV12.Height = h
			dstNV12.YStride = dstYStride
			dstNV12.UVStride = dstUVStride
			dstNV12.Matrix = matrix
			dstNV12.FullRange = fullRange

		default:
			atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
			return dstRGBA, dstNV12, FrameMeta{}, false, false, fmt.Errorf("unsupported shm pixel format %d", format)
		}

		seqAfter := atomic.LoadUint64(&sm.seq)
		atomic.StoreUint32(&hdr.readingSlot, shmNoSlot)
		if seqAfter == seqBefore {
			return dstRGBA, dstNV12, FrameMeta{
				Seq:         seqBefore,
				Width:       w,
				Height:      h,
				Orientation: orient,
				Format:      format,
				Matrix:      matrix,
				FullRange:   fullRange,
				TimestampNs: ts,
			}, true, false, nil
		}
	}
	// 若仍有更新帧未读出（被并发写打断），返回 contested=true 通知宿主补排重试。
	latestAfter := atomic.LoadUint64(&hdr.latestSeq)
	return dstRGBA, dstNV12, FrameMeta{}, false, latestAfter > lastSeq, nil
}

// SendFD 经 Unix Domain Socket 使用 SCM_RIGHTS 发送文件描述符，附带 1 字节唤醒载荷。
func SendFD(conn *net.UnixConn, f *os.File) error {
	if conn == nil || f == nil {
		return errors.New("send fd: nil conn or file")
	}
	rights := unix.UnixRights(int(f.Fd()))
	n, oobn, err := conn.WriteMsgUnix([]byte{1}, rights, nil)
	if err != nil {
		return fmt.Errorf("send fd: %w", err)
	}
	if n != 1 || oobn != len(rights) {
		return fmt.Errorf("send fd: short write (%d, %d)", n, oobn)
	}
	return nil
}

// RecvFD 经 Unix Domain Socket 接收单个 SCM_RIGHTS 文件描述符。
func RecvFD(conn *net.UnixConn, name string) (*os.File, error) {
	if conn == nil {
		return nil, errors.New("recv fd: nil conn")
	}
	buf := make([]byte, 1)
	oob := make([]byte, unix.CmsgSpace(4))
	_, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, fmt.Errorf("recv fd: %w", err)
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, fmt.Errorf("parse control message: %w", err)
	}
	for _, m := range msgs {
		fds, err := unix.ParseUnixRights(&m)
		if err != nil {
			return nil, fmt.Errorf("parse unix rights: %w", err)
		}
		if len(fds) > 0 {
			for _, extra := range fds[1:] {
				_ = unix.Close(extra)
			}
			return os.NewFile(uintptr(fds[0]), name), nil
		}
	}
	return nil, errors.New("recv fd: no file descriptor received")
}

// Socketpair 创建一对已连接的 Unix Stream 文件描述符（带 CLOEXEC），供父子进程双向 RPC 使用。
func Socketpair() (parentConn *net.UnixConn, childFile *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("socketpair: %w", err)
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	pf := os.NewFile(uintptr(fds[0]), "plugin-rpc-parent")
	cf := os.NewFile(uintptr(fds[1]), "plugin-rpc-child")
	fc, err := net.FileConn(pf)
	_ = pf.Close()
	if err != nil {
		_ = cf.Close()
		return nil, nil, fmt.Errorf("socketpair fileconn: %w", err)
	}
	uc, ok := fc.(*net.UnixConn)
	if !ok {
		_ = fc.Close()
		_ = cf.Close()
		return nil, nil, errors.New("socketpair did not return unix conn")
	}
	return uc, cf, nil
}
