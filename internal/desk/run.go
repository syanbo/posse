package desk

import (
	"errors"
	"io"
	"runtime"
)

// Options 是桌面子进程的运行参数。Control 读到 EOF 就退出。
// Frames 和 Control 为空时用标准输出和标准输入。
type Options struct {
	Control io.Reader
	Frames  io.Writer
	Log     io.Writer

	// Seconds 到点就自己停。给不经过父进程的试跑用；父进程拉起时靠关掉 Control。
	Seconds int
	// Codec 是 hevc 或 h264。Bench 时忽略，两种都跑。
	Codec    string
	Bench    bool
	Probe    bool
	SelfTest bool
	// InputTest 不采集，把指针移到屏幕中心、单击、打一个字母，用来手动验收。
	InputTest bool
	Mov       string
	// Exclude 是采集时排除窗口的 App bundle id，可重复。
	Exclude []string
	// ExcludeWindows 是整屏采集时按 CGWindowID 排除的窗口（如隐私屏保遮罩窗），可重复。
	ExcludeWindows []uint32
	// LongEdge 是输出长边的像素上限，0 用 1920。
	LongEdge int
	// Resolution 为固定矩形上限的档位，0 沿用 LongEdge。
	Resolution uint32
	// Quiet 不每秒记编码统计，结束时仍记一行汇总。常驻进程拉起时用：日志进 daemon.log
	Quiet bool
	// Display 是开始时看哪块屏（CGDirectDisplayID），0 或已经不在了用主屏
	Display uint32
	// Home 是 Posse 数据目录，用于读写 desk-display-restore.json 持久化还原信息。
	Home string
	// AutoVirtual 在无头 Mac 无活跃物理屏时，自动于首帧前创建 HiDPI 虚拟屏。
	AutoVirtual   bool
	VirtualWidth  int
	VirtualHeight int
	VirtualHiDPI  bool
	// HideCursor 隐藏视频流内光标并经 KindCursor 独立下发形态，供观看端 0 延迟本地渲染。
	HideCursor bool
	// CaptureAudio 开启 ScreenCaptureKit 系统音频采集并经 AudioToolbox Opus 编码下发 KindAudio。
	CaptureAudio bool
}

// Run 跑桌面子进程。非 macOS 直接报错。
func Run(o Options) error {
	if runtime.GOOS != "darwin" {
		return errors.New("desk: the desktop helper only runs on macOS")
	}
	return runDarwin(o)
}
