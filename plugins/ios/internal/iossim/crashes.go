package iossim

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultCrashListLimit = 20
	defaultCrashMaxFrames = 40
	maxCrashFileSize      = 16 << 20 // 16 MiB
)

// CrashSummary 描述一条模拟器或真机崩溃报告的索引摘要。
type CrashSummary struct {
	Name            string    `json:"name"`
	Path            string    `json:"path"`
	VirtualPath     string    `json:"virtualPath"`
	Size            int64     `json:"size"`
	ModTime         time.Time `json:"modTime"`
	Timestamp       string    `json:"timestamp,omitempty"`
	IncidentID      string    `json:"incidentId,omitempty"`
	Process         string    `json:"process,omitempty"`
	BundleID        string    `json:"bundleId,omitempty"`
	Version         string    `json:"version,omitempty"`
	PID             int       `json:"pid,omitempty"`
	SimulatorUDID   string    `json:"simulatorUdid,omitempty"`
	ExceptionType   string    `json:"exceptionType,omitempty"`
	ExceptionSignal string    `json:"exceptionSignal,omitempty"`
	ExceptionSub    string    `json:"exceptionSubtype,omitempty"`
	Termination     string    `json:"termination,omitempty"`
	ASI             []string  `json:"asi,omitempty"`
	Format          string    `json:"format"` // "ips" 或 "crash"
}

// CrashFrame 描述崩溃堆栈中的单条调用栈帧。
type CrashFrame struct {
	Index          int    `json:"index"`
	Image          string `json:"image,omitempty"`
	Address        string `json:"address,omitempty"`
	Symbol         string `json:"symbol,omitempty"`
	SymbolLocation uint64 `json:"symbolLocation,omitempty"`
	ImageOffset    uint64 `json:"imageOffset,omitempty"`
	SourceFile     string `json:"sourceFile,omitempty"`
	SourceLine     int    `json:"sourceLine,omitempty"`
	Raw            string `json:"raw,omitempty"`
}

// CrashThread 描述崩溃报告中的单条线程堆栈。
type CrashThread struct {
	Index           int          `json:"index"`
	ID              uint64       `json:"id,omitempty"`
	Name            string       `json:"name,omitempty"`
	Queue           string       `json:"queue,omitempty"`
	Crashed         bool         `json:"crashed,omitempty"`
	Frames          []CrashFrame `json:"frames"`
	TruncatedFrames int          `json:"truncatedFrames,omitempty"`
}

// CrashReport 表示解析后的完整崩溃报告（摘要 + 异常信息 + 故障线程堆栈）。
type CrashReport struct {
	CrashSummary
	OSVersion              string        `json:"osVersion,omitempty"`
	CPUType                string        `json:"cpuType,omitempty"`
	ProcPath               string        `json:"procPath,omitempty"`
	FaultingThread         int           `json:"faultingThread"`
	LastExceptionBacktrace []CrashFrame  `json:"lastExceptionBacktrace,omitempty"`
	Threads                []CrashThread `json:"threads,omitempty"`
	Raw                    string        `json:"raw,omitempty"`
}

// CrashListOptions 控制模拟器崩溃日志扫描与筛选条件。
type CrashListOptions struct {
	Process        string        // 按进程名、bundleId 或文件名做不区分大小写的子串过滤
	Since          time.Duration // 仅保留近 Since 内的崩溃（<=0 不过滤）
	Limit          int           // 最多返回条数（<=0 默认 20）
	IncludeRetired bool          // 是否同时扫描 DiagnosticReports/Retired
	Dirs           []string      // 可选覆盖扫描目录（用于单测隔离）
	Now            time.Time     // 可选覆盖当前时间（用于单测）
}

// CrashReadOptions 控制单份崩溃报告的解析细节。
type CrashReadOptions struct {
	MaxFrames  int  // 每条线程最多保留的帧数（0 默认 40，<0 不截断）
	AllThreads bool // 是否输出全部线程（默认仅输出故障线程）
	IncludeRaw bool // 是否附带原始文件内容
}

var (
	reSimDevicePath = regexp.MustCompile(`(?i)/CoreSimulator/Devices/([0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12})/`)
	reSimCoalition  = regexp.MustCompile(`(?i)com\.apple\.CoreSimulator\.SimDevice\.([0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12})`)
	reCrashThread   = regexp.MustCompile(`^Thread\s+(\d+)(?:\s+Crashed)?(?:\s*::\s*(.*))?:`)
	reCrashProcLine = regexp.MustCompile(`^(.+?)\s+\[(\d+)\]`)
)

// DefaultSimulatorCrashDirs 返回 macOS 上可能存放指定模拟器崩溃日志的本地目录列表。
func DefaultSimulatorCrashDirs(udid string, includeRetired bool) []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		diag := filepath.Join(home, "Library", "Logs", "DiagnosticReports")
		dirs = append(dirs, diag)
		if includeRetired {
			dirs = append(dirs, filepath.Join(diag, "Retired"))
		}
		if norm := normSimUDID(udid); norm != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "Logs", "CoreSimulator", norm, "CrashReporter"))
		}
	}
	dirs = append(dirs, "/Library/Logs/DiagnosticReports")
	if includeRetired {
		dirs = append(dirs, "/Library/Logs/DiagnosticReports/Retired")
	}
	return dirs
}

// ListSimulatorCrashes 扫描本地诊断日志目录，精准筛选归属指定模拟器 UDID 的崩溃报告（按时间倒序）。
func ListSimulatorCrashes(udid string, opts CrashListOptions) ([]CrashSummary, error) {
	wantUDID := normSimUDID(udid)
	if wantUDID == "" {
		return nil, errors.New("simulator UDID is required")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultCrashListLimit
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	var cutoff time.Time
	if opts.Since > 0 {
		cutoff = now.Add(-opts.Since)
	}
	dirs := opts.Dirs
	if len(dirs) == 0 {
		dirs = DefaultSimulatorCrashDirs(wantUDID, opts.IncludeRetired)
	}

	procFilter := strings.ToLower(strings.TrimSpace(opts.Process))
	seenPath := map[string]bool{}
	seenIncident := map[string]bool{}
	var out []CrashSummary

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		isRetired := strings.EqualFold(filepath.Base(dir), "Retired")
		dirUDID := extractUDIDFromDir(dir)

		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if ext != ".ips" && ext != ".crash" {
				continue
			}
			full := filepath.Clean(filepath.Join(dir, name))
			if seenPath[full] {
				continue
			}
			seenPath[full] = true

			info, err := ent.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxCrashFileSize {
				continue
			}
			// 用文件 mtime（放宽 2 分钟避免跨秒/写盘延迟）提前跳过过旧报告，减少大目录扫描开销。
			if !cutoff.IsZero() && info.ModTime().Add(2*time.Minute).Before(cutoff) {
				continue
			}

			raw, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			rep, err := parseCrashBytes(raw, full, info.Size(), info.ModTime(), isRetired, dirUDID, CrashReadOptions{MaxFrames: 1})
			if err != nil {
				continue
			}
			if normSimUDID(rep.SimulatorUDID) != wantUDID {
				continue
			}
			if !cutoff.IsZero() {
				ts := crashSortTime(rep.CrashSummary)
				if ts.Before(cutoff) {
					continue
				}
			}
			if procFilter != "" && !matchesCrashProcess(rep.CrashSummary, procFilter) {
				continue
			}
			if rep.IncidentID != "" {
				if seenIncident[rep.IncidentID] {
					continue
				}
				seenIncident[rep.IncidentID] = true
			}
			out = append(out, rep.CrashSummary)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		ti, tj := crashSortTime(out[i]), crashSortTime(out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].Name > out[j].Name
	})

	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ResolveSimulatorCrash 根据目标标识（"latest" / 序号 "1".."N" / 文件名 / "/crashes/..." / 本地路径）定位并解析模拟器崩溃报告。
func ResolveSimulatorCrash(udid, target string, listOpts CrashListOptions, readOpts CrashReadOptions) (*CrashReport, error) {
	want := strings.TrimSpace(target)
	if want == "" || strings.EqualFold(want, "latest") {
		listOpts.Limit = max(listOpts.Limit, 1)
		items, err := ListSimulatorCrashes(udid, listOpts)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			if strings.TrimSpace(listOpts.Process) != "" {
				return nil, fmt.Errorf("no simulator crash logs found for %s matching %q", udid, listOpts.Process)
			}
			return nil, fmt.Errorf("no simulator crash logs found for %s", udid)
		}
		return ReadCrashReport(items[0].Path, readOpts)
	}

	// 支持传列表序号（1-based，如 `posse ios crashes 1`）。
	if idx, err := strconv.Atoi(want); err == nil && idx >= 1 {
		if listOpts.Limit < idx {
			listOpts.Limit = max(idx, defaultCrashListLimit)
		}
		items, err := ListSimulatorCrashes(udid, listOpts)
		if err != nil {
			return nil, err
		}
		if idx > len(items) {
			return nil, fmt.Errorf("crash index %d out of range (found %d crashes for %s)", idx, len(items), udid)
		}
		return ReadCrashReport(items[idx-1].Path, readOpts)
	}

	// 规范化 `/crashes/[Retired/]<name>` 虚拟路径或纯文件名，仅允许命中归属当前模拟器的报告。
	cleanTarget := strings.TrimPrefix(want, "/crashes/")
	cleanTarget = strings.TrimPrefix(cleanTarget, "crashes/")
	if strings.HasPrefix(strings.ToLower(cleanTarget), "retired/") {
		listOpts.IncludeRetired = true
	}

	// 若用户传了存在的绝对路径，仍校验其是否归属目标模拟器，防止误读宿主机其他文件。
	if filepath.IsAbs(want) && !strings.HasPrefix(want, "/crashes/") {
		rep, err := ReadCrashReport(want, readOpts)
		if err != nil {
			return nil, err
		}
		if normSimUDID(udid) != "" && rep.SimulatorUDID != "" && normSimUDID(rep.SimulatorUDID) != normSimUDID(udid) {
			return nil, fmt.Errorf("crash file %q belongs to simulator %s, not %s", filepath.Base(want), rep.SimulatorUDID, udid)
		}
		return rep, nil
	}

	searchOpts := listOpts
	searchOpts.Limit = max(searchOpts.Limit, 500)
	searchOpts.Process = ""
	searchOpts.Since = 0
	items, err := ListSimulatorCrashes(udid, searchOpts)
	if err != nil {
		return nil, err
	}
	baseWant := filepath.Base(cleanTarget)
	for _, it := range items {
		if strings.EqualFold(it.VirtualPath, want) ||
			strings.EqualFold(strings.TrimPrefix(it.VirtualPath, "/crashes/"), cleanTarget) ||
			strings.EqualFold(it.Name, baseWant) {
			return ReadCrashReport(it.Path, readOpts)
		}
	}
	return nil, fmt.Errorf("crash report %q not found for simulator %s", target, udid)
}

// ReadCrashReport 从本地文件路径读取并解析 .ips 或 .crash 报告（模拟器与真机拉取下来的文件均可复用）。
func ReadCrashReport(filePath string, opts CrashReadOptions) (*CrashReport, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", filePath)
	}
	if info.Size() > maxCrashFileSize {
		return nil, fmt.Errorf("crash file %q exceeds %d MiB limit", filepath.Base(filePath), maxCrashFileSize>>20)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	isRetired := strings.EqualFold(filepath.Base(filepath.Dir(filePath)), "Retired")
	dirUDID := extractUDIDFromDir(filepath.Dir(filePath))
	return parseCrashBytes(raw, filePath, info.Size(), info.ModTime(), isRetired, dirUDID, opts)
}

// ParseCrashBytes 解析内存中的 .ips 或 .crash 字节流。
func ParseCrashBytes(raw []byte, name string, opts CrashReadOptions) (*CrashReport, error) {
	return parseCrashBytes(raw, name, int64(len(raw)), time.Time{}, false, "", opts)
}

func parseCrashBytes(raw []byte, filePath string, size int64, modTime time.Time, isRetired bool, dirUDID string, opts CrashReadOptions) (*CrashReport, error) {
	if opts.MaxFrames == 0 {
		opts.MaxFrames = defaultCrashMaxFrames
	}
	name := filepath.Base(filePath)
	virt := path.Join("/crashes", name)
	if isRetired {
		virt = path.Join("/crashes/Retired", name)
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty crash file")
	}

	var rep *CrashReport
	var err error
	if trimmed[0] == '{' {
		rep, err = parseIPSJSON(trimmed, opts)
		if err != nil {
			return nil, err
		}
		rep.Format = "ips"
	} else {
		rep, err = parseLegacyCrashText(string(raw), opts)
		if err != nil {
			return nil, err
		}
		rep.Format = "crash"
	}

	rep.Name = name
	rep.Path = filePath
	rep.VirtualPath = virt
	rep.Size = size
	rep.ModTime = modTime
	if rep.SimulatorUDID == "" && dirUDID != "" {
		rep.SimulatorUDID = dirUDID
	}
	if rep.Timestamp == "" && !modTime.IsZero() {
		rep.Timestamp = modTime.Format("2006-01-02 15:04:05 -0700")
	}
	if opts.IncludeRaw {
		rep.Raw = string(raw)
	}
	return rep, nil
}

type ipsHeader struct {
	AppName      string `json:"app_name"`
	Name         string `json:"name"`
	Timestamp    string `json:"timestamp"`
	AppVersion   string `json:"app_version"`
	BuildVersion string `json:"build_version"`
	Platform     int    `json:"platform"`
	BugType      string `json:"bug_type"`
	OSVersion    string `json:"os_version"`
	IncidentID   string `json:"incident_id"`
}

type ipsUsedImage struct {
	Name               string `json:"name"`
	Path               string `json:"path"`
	Base               uint64 `json:"base"`
	Size               uint64 `json:"size"`
	UUID               string `json:"uuid"`
	Arch               string `json:"arch"`
	CFBundleIdentifier string `json:"CFBundleIdentifier"`
}

type ipsFrame struct {
	ImageOffset    uint64 `json:"imageOffset"`
	Symbol         string `json:"symbol"`
	SymbolLocation uint64 `json:"symbolLocation"`
	ImageIndex     int    `json:"imageIndex"`
	SourceFile     string `json:"sourceFile"`
	SourceLine     int    `json:"sourceLine"`
}

type ipsThread struct {
	ID        uint64     `json:"id"`
	Name      string     `json:"name"`
	Queue     string     `json:"queue"`
	Triggered bool       `json:"triggered"`
	Frames    []ipsFrame `json:"frames"`
}

type ipsBody struct {
	Incident        string `json:"incident"`
	PID             int    `json:"pid"`
	CPUType         string `json:"cpuType"`
	CaptureTime     string `json:"captureTime"`
	ProcName        string `json:"procName"`
	ProcPath        string `json:"procPath"`
	CoalitionName   string `json:"coalitionName"`
	ResponsibleProc string `json:"responsibleProc"`
	CodeSigningID   string `json:"codeSigningID"`
	OSVersion       struct {
		Train string `json:"train"`
		Build string `json:"build"`
	} `json:"osVersion"`
	BundleInfo struct {
		CFBundleIdentifier         string `json:"CFBundleIdentifier"`
		CFBundleShortVersionString string `json:"CFBundleShortVersionString"`
		CFBundleVersion            string `json:"CFBundleVersion"`
	} `json:"bundleInfo"`
	Exception struct {
		Type    string `json:"type"`
		Signal  string `json:"signal"`
		Subtype string `json:"subtype"`
		Codes   string `json:"codes"`
	} `json:"exception"`
	Termination struct {
		Namespace string   `json:"namespace"`
		Code      int64    `json:"code"`
		Indicator string   `json:"indicator"`
		ByProc    string   `json:"byProc"`
		Reasons   []string `json:"reasons"`
	} `json:"termination"`
	ASI                    map[string][]string `json:"asi"`
	FaultingThread         *int                `json:"faultingThread"`
	LastExceptionBacktrace []ipsFrame          `json:"lastExceptionBacktrace"`
	Threads                []ipsThread         `json:"threads"`
	UsedImages             []ipsUsedImage      `json:"usedImages"`
}

func parseIPSJSON(raw []byte, opts CrashReadOptions) (*CrashReport, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var first json.RawMessage
	if err := dec.Decode(&first); err != nil {
		return nil, fmt.Errorf("decode ips header: %w", err)
	}
	var second json.RawMessage
	errSecond := dec.Decode(&second)

	var hdr ipsHeader
	var body ipsBody
	if errSecond == nil && len(second) > 0 {
		// 标准两段式 IPS v2：首段为 header JSON，次段为 body JSON。
		_ = json.Unmarshal(first, &hdr)
		if err := json.Unmarshal(second, &body); err != nil {
			return nil, fmt.Errorf("decode ips body: %w", err)
		}
	} else {
		// 兼容单段 JSON。
		_ = json.Unmarshal(first, &hdr)
		if err := json.Unmarshal(first, &body); err != nil {
			return nil, fmt.Errorf("decode ips single object: %w", err)
		}
	}

	rep := &CrashReport{
		FaultingThread: -1,
		CPUType:        body.CPUType,
		ProcPath:       body.ProcPath,
	}
	rep.Process = firstNonEmpty(body.ProcName, hdr.AppName, hdr.Name)
	rep.BundleID = firstNonEmpty(body.BundleInfo.CFBundleIdentifier, body.CodeSigningID)
	rep.Version = formatBundleVersion(
		firstNonEmpty(body.BundleInfo.CFBundleShortVersionString, hdr.AppVersion),
		firstNonEmpty(body.BundleInfo.CFBundleVersion, hdr.BuildVersion),
	)
	rep.PID = body.PID
	rep.IncidentID = firstNonEmpty(body.Incident, hdr.IncidentID)
	rep.Timestamp = firstNonEmpty(body.CaptureTime, hdr.Timestamp)
	if body.OSVersion.Train != "" {
		rep.OSVersion = body.OSVersion.Train
		if body.OSVersion.Build != "" {
			rep.OSVersion += " (" + body.OSVersion.Build + ")"
		}
	} else {
		rep.OSVersion = hdr.OSVersion
	}

	rep.ExceptionType = body.Exception.Type
	rep.ExceptionSignal = body.Exception.Signal
	rep.ExceptionSub = firstNonEmpty(body.Exception.Subtype, body.Exception.Codes)
	rep.Termination = formatTermination(body.Termination.Namespace, body.Termination.Indicator, body.Termination.Reasons)
	rep.ASI = flattenASI(body.ASI)
	rep.SimulatorUDID = extractSimUDIDFromIPS(&body)

	// 解析 LastExceptionBacktrace（ObjC/Swift 未捕获异常的真实抛出栈）。
	if len(body.LastExceptionBacktrace) > 0 {
		rep.LastExceptionBacktrace = resolveIPSFrames(body.LastExceptionBacktrace, body.UsedImages, opts.MaxFrames)
	}

	faultIdx := -1
	if body.FaultingThread != nil && *body.FaultingThread >= 0 && *body.FaultingThread < len(body.Threads) {
		faultIdx = *body.FaultingThread
	} else {
		for i, th := range body.Threads {
			if th.Triggered {
				faultIdx = i
				break
			}
		}
	}
	rep.FaultingThread = faultIdx

	if opts.AllThreads {
		for i, th := range body.Threads {
			rep.Threads = append(rep.Threads, buildCrashThread(i, th, i == faultIdx, body.UsedImages, opts.MaxFrames))
		}
	} else if faultIdx >= 0 && faultIdx < len(body.Threads) {
		rep.Threads = []CrashThread{
			buildCrashThread(faultIdx, body.Threads[faultIdx], true, body.UsedImages, opts.MaxFrames),
		}
	}
	return rep, nil
}

func buildCrashThread(idx int, th ipsThread, crashed bool, images []ipsUsedImage, maxFrames int) CrashThread {
	total := len(th.Frames)
	frames := resolveIPSFrames(th.Frames, images, maxFrames)
	trunc := 0
	if maxFrames > 0 && total > len(frames) {
		trunc = total - len(frames)
	}
	return CrashThread{
		Index:           idx,
		ID:              th.ID,
		Name:            th.Name,
		Queue:           th.Queue,
		Crashed:         crashed || th.Triggered,
		Frames:          frames,
		TruncatedFrames: trunc,
	}
}

func resolveIPSFrames(in []ipsFrame, images []ipsUsedImage, maxFrames int) []CrashFrame {
	limit := len(in)
	if maxFrames > 0 && limit > maxFrames {
		limit = maxFrames
	}
	out := make([]CrashFrame, 0, limit)
	for i := range limit {
		f := in[i]
		cf := CrashFrame{
			Index:          i,
			Symbol:         f.Symbol,
			SymbolLocation: f.SymbolLocation,
			ImageOffset:    f.ImageOffset,
			SourceFile:     f.SourceFile,
			SourceLine:     f.SourceLine,
		}
		if f.ImageIndex >= 0 && f.ImageIndex < len(images) {
			img := images[f.ImageIndex]
			cf.Image = firstNonEmpty(img.Name, filepath.Base(img.Path), img.CFBundleIdentifier)
			if img.Base > 0 {
				cf.Address = fmt.Sprintf("0x%016x", img.Base+f.ImageOffset)
			}
		}
		if cf.Image == "" {
			cf.Image = "???"
		}
		out = append(out, cf)
	}
	return out
}

func extractSimUDIDFromIPS(body *ipsBody) string {
	if m := reSimCoalition.FindStringSubmatch(body.CoalitionName); len(m) == 2 {
		return strings.ToUpper(m[1])
	}
	if m := reSimDevicePath.FindStringSubmatch(body.ProcPath); len(m) == 2 {
		return strings.ToUpper(m[1])
	}
	for _, img := range body.UsedImages {
		if m := reSimDevicePath.FindStringSubmatch(img.Path); len(m) == 2 {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

func extractUDIDFromDir(dir string) string {
	clean := filepath.ToSlash(dir)
	parts := strings.Split(clean, "/")
	for i := range len(parts) - 1 {
		if strings.EqualFold(parts[i], "CoreSimulator") && i+1 < len(parts) {
			cand := strings.ToUpper(parts[i+1])
			if len(cand) == 36 && strings.Count(cand, "-") == 4 {
				return cand
			}
		}
	}
	return ""
}

func parseLegacyCrashText(text string, opts CrashReadOptions) (*CrashReport, error) {
	rep := &CrashReport{FaultingThread: -1}
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var section string
	var curThread *CrashThread
	var allThreads []CrashThread
	flushThread := func() {
		if curThread != nil {
			allThreads = append(allThreads, *curThread)
			curThread = nil
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		trim := strings.TrimSpace(line)

		if rep.SimulatorUDID == "" {
			if m := reSimCoalition.FindStringSubmatch(line); len(m) == 2 {
				rep.SimulatorUDID = strings.ToUpper(m[1])
			} else if m := reSimDevicePath.FindStringSubmatch(line); len(m) == 2 {
				rep.SimulatorUDID = strings.ToUpper(m[1])
			}
		}

		if trim == "" {
			if section == "asi" || section == "last_exc" {
				section = ""
			}
			if curThread != nil {
				flushThread()
			}
			continue
		}

		switch {
		case strings.HasPrefix(line, "Incident Identifier:"):
			rep.IncidentID = strings.TrimSpace(strings.TrimPrefix(line, "Incident Identifier:"))
			continue
		case strings.HasPrefix(line, "Process:"):
			val := strings.TrimSpace(strings.TrimPrefix(line, "Process:"))
			if m := reCrashProcLine.FindStringSubmatch(val); len(m) == 3 {
				rep.Process = strings.TrimSpace(m[1])
				rep.PID, _ = strconv.Atoi(m[2])
			} else {
				rep.Process = val
			}
			continue
		case strings.HasPrefix(line, "Path:"):
			rep.ProcPath = strings.TrimSpace(strings.TrimPrefix(line, "Path:"))
			continue
		case strings.HasPrefix(line, "Identifier:"):
			rep.BundleID = strings.TrimSpace(strings.TrimPrefix(line, "Identifier:"))
			continue
		case strings.HasPrefix(line, "Version:"):
			rep.Version = strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
			continue
		case strings.HasPrefix(line, "Code Type:"):
			rep.CPUType = strings.TrimSpace(strings.TrimPrefix(line, "Code Type:"))
			continue
		case strings.HasPrefix(line, "Date/Time:"):
			rep.Timestamp = strings.TrimSpace(strings.TrimPrefix(line, "Date/Time:"))
			continue
		case strings.HasPrefix(line, "OS Version:"):
			rep.OSVersion = strings.TrimSpace(strings.TrimPrefix(line, "OS Version:"))
			continue
		case strings.HasPrefix(line, "Exception Type:"):
			val := strings.TrimSpace(strings.TrimPrefix(line, "Exception Type:"))
			if l := strings.Index(val, "("); l > 0 && strings.HasSuffix(val, ")") {
				rep.ExceptionType = strings.TrimSpace(val[:l])
				rep.ExceptionSignal = strings.TrimSpace(val[l+1 : len(val)-1])
			} else {
				rep.ExceptionType = val
			}
			continue
		case strings.HasPrefix(line, "Exception Codes:"):
			rep.ExceptionSub = strings.TrimSpace(strings.TrimPrefix(line, "Exception Codes:"))
			continue
		case strings.HasPrefix(line, "Termination Reason:"):
			rep.Termination = strings.TrimSpace(strings.TrimPrefix(line, "Termination Reason:"))
			continue
		case strings.HasPrefix(line, "Crashed Thread:"):
			fields := strings.Fields(strings.TrimPrefix(line, "Crashed Thread:"))
			if len(fields) > 0 {
				if n, err := strconv.Atoi(fields[0]); err == nil {
					rep.FaultingThread = n
				}
			}
			continue
		case strings.HasPrefix(line, "Application Specific Information:"):
			flushThread()
			section = "asi"
			if rest := strings.TrimSpace(strings.TrimPrefix(line, "Application Specific Information:")); rest != "" {
				rep.ASI = append(rep.ASI, rest)
			}
			continue
		case strings.HasPrefix(line, "Last Exception Backtrace:"):
			flushThread()
			section = "last_exc"
			continue
		}

		if m := reCrashThread.FindStringSubmatch(line); len(m) >= 2 {
			flushThread()
			section = "thread"
			idx, _ := strconv.Atoi(m[1])
			crashed := strings.Contains(line, "Crashed:") || idx == rep.FaultingThread
			if crashed && rep.FaultingThread < 0 {
				rep.FaultingThread = idx
			}
			name := ""
			if len(m) >= 3 {
				name = strings.TrimSpace(m[2])
			}
			curThread = &CrashThread{Index: idx, Name: name, Crashed: crashed}
			continue
		}

		switch section {
		case "asi":
			rep.ASI = append(rep.ASI, trim)
		case "last_exc":
			if opts.MaxFrames <= 0 || len(rep.LastExceptionBacktrace) < opts.MaxFrames {
				rep.LastExceptionBacktrace = append(rep.LastExceptionBacktrace, CrashFrame{
					Index: len(rep.LastExceptionBacktrace),
					Raw:   trim,
				})
			}
		case "thread":
			if curThread != nil {
				if opts.MaxFrames > 0 && len(curThread.Frames) >= opts.MaxFrames {
					curThread.TruncatedFrames++
				} else {
					curThread.Frames = append(curThread.Frames, CrashFrame{
						Index: len(curThread.Frames),
						Raw:   trim,
					})
				}
			}
		}
	}
	flushThread()

	if opts.AllThreads {
		rep.Threads = allThreads
	} else {
		for _, th := range allThreads {
			if th.Crashed || th.Index == rep.FaultingThread {
				rep.Threads = []CrashThread{th}
				break
			}
		}
	}
	return rep, nil
}

func formatBundleVersion(shortVer, buildVer string) string {
	switch {
	case shortVer != "" && buildVer != "" && shortVer != buildVer:
		return shortVer + " (" + buildVer + ")"
	case shortVer != "":
		return shortVer
	default:
		return buildVer
	}
}

func formatTermination(ns, indicator string, reasons []string) string {
	var parts []string
	if ns != "" && indicator != "" {
		parts = append(parts, ns+": "+indicator)
	} else if indicator != "" {
		parts = append(parts, indicator)
	} else if ns != "" {
		parts = append(parts, ns)
	}
	for _, r := range reasons {
		if s := strings.TrimSpace(r); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " | ")
}

func flattenASI(m map[string][]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		for _, v := range m[k] {
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func crashSortTime(s CrashSummary) time.Time {
	for _, layout := range []string{
		"2006-01-02 15:04:05.9999 -0700",
		"2006-01-02 15:04:05.00 -0700",
		"2006-01-02 15:04:05 -0700",
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, strings.TrimSpace(s.Timestamp)); err == nil {
			return t
		}
	}
	return s.ModTime
}

func matchesCrashProcess(s CrashSummary, needle string) bool {
	return strings.Contains(strings.ToLower(s.Process), needle) ||
		strings.Contains(strings.ToLower(s.BundleID), needle) ||
		strings.Contains(strings.ToLower(s.Name), needle)
}

// CrashReasonSummary 返回紧凑的一行异常原因描述（用于列表和报告头）。
func (s CrashSummary) CrashReasonSummary() string {
	var parts []string
	exc := s.ExceptionType
	if s.ExceptionSignal != "" {
		if exc != "" {
			exc += " (" + s.ExceptionSignal + ")"
		} else {
			exc = s.ExceptionSignal
		}
	}
	if exc != "" {
		parts = append(parts, exc)
	}
	if s.Termination != "" {
		parts = append(parts, s.Termination)
	} else if s.ExceptionSub != "" {
		parts = append(parts, s.ExceptionSub)
	}
	if len(s.ASI) > 0 {
		parts = append(parts, s.ASI[0])
	}
	return strings.Join(parts, " — ")
}

// FormatCrashList 将崩溃列表格式化为紧凑的制表符行，方便人类阅读与 Agent 直接用序号读取堆栈。
func FormatCrashList(items []CrashSummary) string {
	if len(items) == 0 {
		return "(no simulator crashes found)"
	}
	var b strings.Builder
	for i, it := range items {
		ts := it.Timestamp
		if t := crashSortTime(it); !t.IsZero() {
			ts = t.Local().Format("2006-01-02 15:04:05")
		}
		proc := firstNonEmpty(it.Process, it.Name)
		reason := it.CrashReasonSummary()
		if reason == "" {
			reason = "-"
		}
		fmt.Fprintf(&b, "%d\t%s\t%s\t%s\t%s\n", i+1, ts, proc, reason, it.VirtualPath)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatCrashReport 将崩溃报告格式化为易读的摘要与故障线程调用栈。
func FormatCrashReport(r *CrashReport) string {
	if r == nil {
		return ""
	}
	if r.Raw != "" {
		return r.Raw
	}
	var b strings.Builder
	proc := firstNonEmpty(r.Process, r.Name)
	if r.PID > 0 {
		proc = fmt.Sprintf("%s [%d]", proc, r.PID)
	}
	if r.BundleID != "" || r.Version != "" {
		meta := strings.TrimSpace(r.BundleID + " " + r.Version)
		proc += " (" + meta + ")"
	}
	fmt.Fprintf(&b, "Process:       %s\n", proc)
	if r.SimulatorUDID != "" {
		fmt.Fprintf(&b, "Simulator:     %s\n", r.SimulatorUDID)
	}
	if r.Timestamp != "" {
		fmt.Fprintf(&b, "Time:          %s\n", r.Timestamp)
	}
	if r.IncidentID != "" {
		fmt.Fprintf(&b, "Incident:      %s\n", r.IncidentID)
	}
	if r.OSVersion != "" || r.CPUType != "" {
		fmt.Fprintf(&b, "OS / Arch:     %s\n", strings.TrimSpace(r.OSVersion+" / "+r.CPUType))
	}
	exc := r.ExceptionType
	if r.ExceptionSignal != "" {
		if exc != "" {
			exc += " (" + r.ExceptionSignal + ")"
		} else {
			exc = r.ExceptionSignal
		}
	}
	if r.ExceptionSub != "" {
		if exc != "" {
			exc += " — " + r.ExceptionSub
		} else {
			exc = r.ExceptionSub
		}
	}
	if exc != "" {
		fmt.Fprintf(&b, "Exception:     %s\n", exc)
	}
	if r.Termination != "" {
		fmt.Fprintf(&b, "Termination:   %s\n", r.Termination)
	}
	if r.Path != "" {
		fmt.Fprintf(&b, "File:          %s\n", r.Path)
	}
	if len(r.ASI) > 0 {
		b.WriteString("ASI:\n")
		for _, line := range r.ASI {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	if len(r.LastExceptionBacktrace) > 0 {
		b.WriteString("\nLast Exception Backtrace:\n")
		for _, f := range r.LastExceptionBacktrace {
			fmt.Fprintf(&b, "  %s\n", formatCrashFrame(f))
		}
	}
	for _, th := range r.Threads {
		header := fmt.Sprintf("Thread %d", th.Index)
		if th.Crashed {
			header = fmt.Sprintf("Crashed Thread %d", th.Index)
		}
		var extras []string
		if th.Name != "" {
			extras = append(extras, th.Name)
		}
		if th.Queue != "" {
			extras = append(extras, "queue: "+th.Queue)
		}
		if len(extras) > 0 {
			header += " (" + strings.Join(extras, ", ") + ")"
		}
		fmt.Fprintf(&b, "\n%s:\n", header)
		if len(th.Frames) == 0 {
			b.WriteString("  (no frames)\n")
			continue
		}
		for _, f := range th.Frames {
			fmt.Fprintf(&b, "  %s\n", formatCrashFrame(f))
		}
		if th.TruncatedFrames > 0 {
			fmt.Fprintf(&b, "  ... (%d more frames omitted; pass --frames -1 for full stack)\n", th.TruncatedFrames)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatCrashFrame(f CrashFrame) string {
	if f.Raw != "" {
		return f.Raw
	}
	loc := ""
	if f.Symbol != "" {
		if f.SymbolLocation > 0 {
			loc = fmt.Sprintf("%s + %d", f.Symbol, f.SymbolLocation)
		} else {
			loc = f.Symbol
		}
	} else {
		loc = fmt.Sprintf("%s + %d", f.Image, f.ImageOffset)
	}
	if f.SourceFile != "" {
		if f.SourceLine > 0 {
			loc += fmt.Sprintf(" (%s:%d)", f.SourceFile, f.SourceLine)
		} else {
			loc += fmt.Sprintf(" (%s)", f.SourceFile)
		}
	}
	if f.Address != "" {
		return fmt.Sprintf("%-3d %-32s %s  %s", f.Index, f.Image, f.Address, loc)
	}
	return fmt.Sprintf("%-3d %-32s %s", f.Index, f.Image, loc)
}
