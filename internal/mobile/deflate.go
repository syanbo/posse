package mobile

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/klauspost/compress/flate"
)

const (
	// deflateCap 是手机经 runtime.clientCapabilities.update 声明的加密前压缩能力。
	deflateCap = "posse.deflate.v1"

	// 小于阈值或净省不足的帧直接发原始明文，避免小控制帧与不可压缩负载白耗 CPU 或反而膨胀；
	// 超过客户端单帧解压上限（8 MiB）的明文也跳过压缩直通，避免合法大响应触发手机防炸弹断连。
	deflateMinBytes      = 1024
	deflateMaxPlainBytes = 8 << 20
	deflateMinGain       = 64
)

var deflateWriterPool = sync.Pool{
	New: func() any {
		w, err := flate.NewWriter(io.Discard, flate.BestSpeed)
		if err != nil {
			panic(err)
		}
		return w
	},
}

// deflateRaw 用 BestSpeed 将明文压成 raw RFC 1951 deflate 字节流，复用池化 writer 避免每帧分配历史表。
func deflateRaw(plain []byte) ([]byte, error) {
	w := deflateWriterPool.Get().(*flate.Writer)
	defer func() {
		// 归还池前断开对本次输出缓冲的引用，避免大缓冲被池长期钉住。
		w.Reset(io.Discard)
		deflateWriterPool.Put(w)
	}()
	var buf bytes.Buffer
	if capHint := min(len(plain), len(plain)/2+64); capHint > 0 {
		buf.Grow(capHint)
	}
	w.Reset(&buf)
	if _, err := w.Write(plain); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// isBlobChunkFrame 识别 bulk 媒体/文件分块帧，防止已压缩数据进入 deflate 浪费 CPU。
func isBlobChunkFrame(p []byte) bool {
	return len(p) >= bulkHeader && p[0] == bulkMagic && p[1] == bulkVersion && p[2] == opBlobChunk
}

// canTryDeflate 在查询环境变量和连接能力锁前过滤必然不压缩的帧，让高频小帧与已分块/分片帧零锁直通。
func canTryDeflate(plain []byte, baseKind byte) bool {
	if len(plain) < deflateMinBytes || len(plain) > deflateMaxPlainBytes {
		return false
	}
	if baseKind == kindBinary && (isBlobChunkFrame(plain) || isFrameChunkFrame(plain)) {
		return false
	}
	return true
}

// prepareDesktopFrame 在发送锁外决定是否压缩一帧，返回写入帧首字节及 nonce[14] 的最终 kind 与待加密载荷。
func prepareDesktopFrame(plain []byte, baseKind byte, allowDeflate bool) (byte, []byte) {
	if !allowDeflate || !canTryDeflate(plain, baseKind) {
		return baseKind, plain
	}
	comp, err := deflateRaw(plain)
	if err != nil || len(comp) > len(plain)-deflateMinGain {
		return baseKind, plain
	}
	return baseKind | kindFlagDeflate, comp
}

// prepareFrame 先走无锁快路径过滤小帧、超大帧与 opBlobChunk，仅对候选帧检查环境变量与连接能力。
func (c *conn) prepareFrame(plain []byte, baseKind byte) (byte, []byte) {
	if !canTryDeflate(plain, baseKind) {
		return baseKind, plain
	}
	return prepareDesktopFrame(plain, baseKind, c.deflateEnabled())
}

// deflateEnvDisabled 检查进程级回退开关：POSSE_DISABLE_MOBILE_DEFLATE=1 或 POSSE_MOBILE_DEFLATE=0 时禁用压缩。
func deflateEnvDisabled() bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("POSSE_DISABLE_MOBILE_DEFLATE"))); v != "" {
		switch v {
		case "1", "true", "yes", "on":
			return true
		}
	}
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("POSSE_MOBILE_DEFLATE"))); v != "" {
		switch v {
		case "0", "false", "no", "off":
			return true
		}
	}
	return false
}

func (c *conn) deflateEnabled() bool {
	if c.srv != nil && c.srv.disableDeflate.Load() {
		return false
	}
	if deflateEnvDisabled() {
		return false
	}
	return c.hasCapability(deflateCap)
}
