package app

import "github.com/egoist/mygo/ui"

// brandIcon 是各家 agent 的标志，以单色填充路径绘制。
func brandIcon(d string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" fill-rule="evenodd" d="` + d + `"/></svg>`))
}

// icon 解析 24×24 的描边图标，用 currentColor 绘制。描边 1.5 用于文件类型与线条较密的图标，避免小尺寸下细节糊在一起。
// 图形的外框要在 24 格里居中：图标和文字、勾选框按中心对齐，偏了的用外层 translate 挪回来。
func icon(shapes string) *ui.SVG {
	return svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</svg>`)
}

// compactIcon 用于 14–16px 的侧栏、工具栏与紧凑操作图标；1.7 描边在缩小到 ~0.625× 时约 1.06px，刚好压住像素网格而不发虚。
func compactIcon(shapes string) *ui.SVG {
	return svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</svg>`)
}

// svgSource 记着每个图标的 SVG 源码：手机端的文件类型图标由测试照它生成（TestMobileFileIcons）。
var svgSource = map[*ui.SVG]string{}

func svgOf(src string) *ui.SVG {
	s := ui.MustParseSVG([]byte(src))
	svgSource[s] = src
	return s
}

const (
	folderShape   = `<path d="M3.5 7.5a2 2 0 0 1 2-2h3.6l2 2h7.4a2 2 0 0 1 2 2v7.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z"/>`
	fileShape     = `<path d="M6.75 3.75h6.5l4 4v11.5c0 .55-.45 1-1 1h-9.5c-.55 0-1-.45-1-1V4.75c0-.55.45-1 1-1z"/><path d="M13.25 3.75v4h4"/>`
	branchShape   = `<circle cx="7" cy="6" r="2.25"/><circle cx="7" cy="18" r="2.25"/><circle cx="17" cy="7.5" r="2.25"/><path d="M7 8.25v7.5M17 9.75c0 3.75-3.25 5.25-7.5 6"/>`
	terminalShape = `<g transform="translate(0 -0.5)"><path d="m5 16 5-4-5-4M12 17h7"/></g>`
	imageShape    = `<rect x="3.75" y="5" width="16.5" height="14" rx="2.5"/><circle cx="9" cy="10" r="1.6"/><path d="m20.25 15.5-4.5-4.5-8.5 8"/>`
	globeShape    = `<circle cx="12" cy="12" r="8.25"/><path d="M3.75 12h16.5M12 3.75c2.2 2.3 3.25 5.05 3.25 8.25S14.2 17.95 12 20.25C9.8 17.95 8.75 15.2 8.75 12S9.8 6.05 12 3.75z"/>`
	coffeeShape   = `<g transform="translate(-0.5 0.5)"><path d="M17 8.5h1a3 3 0 0 1 0 6h-1"/><path d="M4 8.5h13v6a5 5 0 0 1-5 5H9a5 5 0 0 1-5-5z"/><path d="M8 3.5v2M12 3.5v2"/></g>`
	codeShape     = `<path d="m8.5 7.5-4.5 4.5 4.5 4.5M15.5 7.5l4.5 4.5-4.5 4.5M13.25 5.5l-2.5 13"/>`
	bracesShape   = `<path d="M8.5 4H8a2 2 0 0 0-2 2v3.5a2.5 2.5 0 0 1-2.5 2.5A2.5 2.5 0 0 1 6 14.5V18a2 2 0 0 0 2 2h.5"/><path d="M15.5 4h.5a2 2 0 0 1 2 2v3.5a2.5 2.5 0 0 0 2.5 2.5 2.5 2.5 0 0 0-2.5 2.5V18a2 2 0 0 1-2 2h-.5"/>`
)

const hexPath = `M12 2.75 20 7.375v9.25L12 21.25 4 16.625v-9.25z`

// Antigravity 标志取自 https://github.com/lobehub/lobe-icons（MIT）。
var iconAntigravity = brandIcon(`M21.751 22.607c1.34 1.005 3.35.335 1.508-1.508C17.73 15.74 18.904 1 12.037 1 5.17 1 6.342 15.74.815 21.1c-2.01 2.009.167 2.511 1.507 1.506 5.192-3.517 4.857-9.714 9.715-9.714 4.857 0 4.522 6.197 9.714 9.715z`)

var (
	iconPlus     = compactIcon(`<path d="M12 4v16M4 12h16"/>`)
	iconClose    = compactIcon(`<path d="M17 7 7 17M7 7l10 10"/>`)
	iconSearch   = compactIcon(`<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4 4"/>`)
	iconTerminal = compactIcon(terminalShape)
	// 卡片流视图：上下叠放的结构化对话卡片，与终端符号区分开
	iconCardView    = compactIcon(`<rect x="4" y="4.5" width="16" height="6.25" rx="1.75"/><rect x="4" y="13.25" width="16" height="6.25" rx="1.75"/><path d="M7.5 7.625h5M7.5 16.375h8"/>`)
	iconHost        = compactIcon(`<rect x="3.5" y="4.25" width="17" height="11.75" rx="2"/><path d="M8.5 19.75h7M12 16v3.75"/>`)
	iconFolder      = icon(folderShape)
	iconBranch      = compactIcon(branchShape)
	iconHome        = compactIcon(`<g transform="translate(0 0.5)"><path d="M4 10.4a1.5 1.5 0 0 1 .55-1.16l6.5-5.3a1.5 1.5 0 0 1 1.9 0l6.5 5.3a1.5 1.5 0 0 1 .55 1.16V18a1.5 1.5 0 0 1-1.5 1.5h-13A1.5 1.5 0 0 1 4 18z"/><path d="M9.75 19.5v-4.75a1 1 0 0 1 1-1h2.5a1 1 0 0 1 1 1v4.75"/></g>`) // 项目下的主工作区，和项目行的文件夹区分开
	iconExtensions  = compactIcon(`<rect x="4" y="4" width="7" height="7" rx="1.75"/><rect x="13" y="4" width="7" height="7" rx="1.75"/><rect x="4" y="13" width="7" height="7" rx="1.75"/><path d="M16.5 13.5v6M13.5 16.5h6"/>`)
	iconPlay        = icon(`<path d="M8.5 6.2v11.6a.6.6 0 0 0 .92.5l9.1-5.8a.6.6 0 0 0 0-1L9.42 5.7a.6.6 0 0 0-.92.5z" fill="currentColor"/>`)
	iconPause       = icon(`<rect x="7" y="5.5" width="3.5" height="13" rx="0.8" fill="currentColor"/><rect x="13.5" y="5.5" width="3.5" height="13" rx="0.8" fill="currentColor"/>`)
	iconLoop        = compactIcon(`<path d="m17 4.5 2.75 2.75L17 10"/><path d="M4.25 11.5v-1.25a3 3 0 0 1 3-3h12.5"/><path d="m7 19.5-2.75-2.75L7 14"/><path d="M19.75 12.5v1.25a3 3 0 0 1-3 3H4.25"/>`)
	iconVolume      = compactIcon(`<path d="M4.5 9.5h3.5l4.75-4v13l-4.75-4H4.5z"/><path d="M16 9a4.25 4.25 0 0 1 0 6M18.75 6.5a7.75 7.75 0 0 1 0 11"/>`)
	iconMute        = compactIcon(`<path d="M4.5 9.5h3.5l4.75-4v13l-4.75-4H4.5z"/><path d="m16.25 9.5 4.5 5M20.75 9.5l-4.5 5"/>`)
	iconImage       = compactIcon(imageShape)
	iconChecker     = icon(`<rect x="4.5" y="4.5" width="15" height="15" rx="2"/><path d="M4.5 4.5h7.5v7.5H4.5zM12 12h7.5v7.5H12z" fill="currentColor" stroke="none"/>`)
	iconCopy        = compactIcon(`<rect x="8.5" y="8.5" width="11" height="11" rx="2.25"/><path d="M15.5 8.5V6.25a1.75 1.75 0 0 0-1.75-1.75h-7.5A1.75 1.75 0 0 0 4.5 6.25v7.5c0 .97.78 1.75 1.75 1.75H8.5"/>`)
	iconExpand      = compactIcon(`<path d="M14.5 4.5h5v5M19.5 4.5 13.75 10.25M9.5 19.5h-5v-5M4.5 19.5l5.75-5.75"/>`)
	iconZoomIn      = compactIcon(`<circle cx="11" cy="11" r="6.5"/><path d="M8.25 11h5.5M11 8.25v5.5M16 16l4 4"/>`)
	iconZoomOut     = compactIcon(`<circle cx="11" cy="11" r="6.5"/><path d="M8.25 11h5.5M16 16l4 4"/>`)
	iconOpen        = compactIcon(`<path d="M13.5 4.5h6v6M19.5 4.5 11 13M18 14v4.25c0 .97-.78 1.75-1.75 1.75h-10.5c-.97 0-1.75-.78-1.75-1.75V7.75C4 6.78 4.78 6 5.75 6H10"/>`)
	iconPhone       = compactIcon(`<rect x="6.5" y="3" width="11" height="18" rx="2.5"/><path d="M10.5 17.75h3"/>`)
	iconWifi        = compactIcon(`<path d="M5 12.55a11 11 0 0 1 14 0M8.53 16.11a6 6 0 0 1 6.95 0"/><circle cx="12" cy="19.5" r="1" fill="currentColor" stroke="none"/>`)
	iconArrowUp     = compactIcon(`<path d="M12 19V5"/><path d="m6 11 6-6 6 6"/>`)
	iconArrowDown   = compactIcon(`<path d="M12 5v14"/><path d="m6 13 6 6 6-6"/>`)
	iconArrowRight  = compactIcon(`<path d="M5 12h14"/><path d="m13 6 6 6-6 6"/>`)
	iconCheck       = compactIcon(`<path d="m5 12.5 4.5 4.5L19 7.5"/>`)
	iconChevron     = compactIcon(`<path d="m9.5 6.5 5.5 5.5-5.5 5.5"/>`)
	iconChevronLeft = compactIcon(`<path d="m14.5 6.5-5.5 5.5 5.5 5.5"/>`)
	iconBellOutline = compactIcon(`<path d="M5.75 15.5h12.5l-1.3-2.2V9.75a4.95 4.95 0 1 0-9.9 0v3.55L5.75 15.5z"/><path d="M9.75 18.25a2.4 2.4 0 0 0 4.5 0"/>`)
	iconBack        = compactIcon(`<path d="M19 12H5M11 6l-6 6 6 6"/>`)
	iconForward     = compactIcon(`<path d="M5 12h14M13 6l6 6-6 6"/>`)
	iconGlobe       = compactIcon(globeShape)
	// 文件夹、文件里一个拐弯的箭头：符号链接（访达替身的样子）
	iconFolderLink = icon(folderShape + `<path d="M9.5 16.25v-1a2.25 2.25 0 0 1 2.25-2.25h3.75"/><path d="m13.75 11 2 2-2 2"/>`)
	iconFileLink   = icon(fileShape + `<path d="M9 17v-.75A2.25 2.25 0 0 1 11.25 14h3"/><path d="m12.75 12 2 2-2 2"/>`)
	iconFile       = icon(fileShape)
	iconChanges    = icon(fileShape + `<path d="M11.5 9.75v4M9.5 11.75h4M9.5 16.5h4"/>`) // 文件加减号：工作区改动文件数
	iconTag        = compactIcon(`<path d="M4.5 4.5h7l8 8-7 7-8-8z"/><circle cx="8.5" cy="8.5" r="1.25"/>`)
	iconRevertHunk = compactIcon(`<path d="m6 7 5 5-5 5M13 7l5 5-5 5"/>`) // diff 里每处改动旁的 >>，照 WebStorm
	iconRollback   = compactIcon(`<g transform="translate(0 -0.5)"><path d="M9 14 4.5 9.5 9 5"/><path d="M4.75 9.5h9.5a5.25 5.25 0 0 1 0 10.5H11"/></g>`)
	iconRedo       = compactIcon(`<g transform="translate(0 -0.5)"><path d="M15 14 19.5 9.5 15 5"/><path d="M19.25 9.5h-9.5a5.25 5.25 0 0 0 0 10.5H13"/></g>`)
	iconRefresh    = compactIcon(`<path d="M19.25 12a7.25 7.25 0 1 1-2.12-5.13"/><path d="M19.5 4.5v3.75h-3.75"/>`)
	iconShelve     = compactIcon(`<rect x="4" y="4.5" width="16" height="5" rx="1.5"/><path d="M5.5 9.5v8.25c0 .97.78 1.75 1.75 1.75h9.5c.97 0 1.75-.78 1.75-1.75V9.5M10 13h4"/>`)
	iconUp         = compactIcon(`<path d="m6.5 14.5 5.5-5.5 5.5 5.5"/>`)
	iconDown       = compactIcon(`<path d="m6.5 9.5 5.5 5.5 5.5-5.5"/>`)
	iconFetch      = compactIcon(`<path d="M17.5 6.5 7 17M7 9.5V17h7.5"/>`)
	iconPush       = compactIcon(`<path d="M6.5 17.5 17 7M9.5 7H17v7.5"/>`)
	iconCommit     = compactIcon(`<circle cx="12" cy="12" r="3.25"/><path d="M3.5 12h5.25M15.25 12h5.25"/>`)
	iconBlame      = icon(`<path d="M4.5 6h4M4.5 10h4M4.5 14h4M4.5 18h4M11.5 6h8M11.5 10h6M11.5 14h8M11.5 18h5"/>`)
	// 樱桃：两颗果子挂在一根分叉的梗上，WebStorm 的 cherry-pick 也用它
	iconCherryPick = icon(`<g transform="translate(0 0.5)"><circle cx="7.5" cy="16.75" r="3.25"/><circle cx="16.75" cy="15.25" r="3.25"/><path d="M7.5 13.5c.6-4 2.6-7.2 5.75-9.25M16.75 12c-1.4-2.6-2.6-5.2-3.5-7.75"/><path d="M13.25 4.25c1.6-1.4 4.1-1.6 6-.6-1.6 1.5-4.1 1.7-6 .6z"/></g>`)
	iconDiff       = compactIcon(`<path d="M4 8h13M13.5 4.5 17 8l-3.5 3.5"/><path d="M20 16H7M10.5 12.5 7 16l3.5 3.5"/>`)
	// 一上一下两个箭头：对调上下两栏
	iconSwap         = compactIcon(`<path d="M8 19.5v-15M4.5 8 8 4.5 11.5 8"/><path d="M16 4.5v15M12.5 16 16 19.5 19.5 16"/>`)
	iconTrash        = compactIcon(`<g transform="translate(0 -0.75)"><path d="M4 7h16M10 11v6M14 11v6M5.5 7l1 12.1a2 2 0 0 0 2 1.9h7a2 2 0 0 0 2-1.9l1-12.1M9 7V4.5h6V7"/></g>`)
	iconGitLog       = compactIcon(`<path d="M6.5 3.75v16.5"/><circle cx="6.5" cy="7" r="2.25" fill="currentColor"/><circle cx="6.5" cy="17" r="2.25" fill="currentColor"/><path d="M11.5 7h8M11.5 12h6M11.5 17h8"/>`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 // 提交时间线，和分支、"历史会话"的时钟区分开
	iconOpLog        = icon(`<rect x="8.5" y="2.75" width="7" height="3.5" rx="1"/><path d="M15.5 4.5h1.75A1.75 1.75 0 0 1 19 6.25v13A1.75 1.75 0 0 1 17.25 21H6.75A1.75 1.75 0 0 1 5 19.25v-13A1.75 1.75 0 0 1 6.75 4.5H8.5"/><path d="m8.25 11.5 1.25 1.25 2-2M8.25 16.5l1.25 1.25 2-2M13.75 12h2.5M13.75 17h2.5"/>`)                                                                                                                                                                                                                                                                                                                                                                                                                                // 操作记录：一张做过的操作清单
	iconSettings     = icon(`<g transform="translate(12 12) scale(0.82) translate(-12 -12)" stroke-width="1.83"><path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z"/><circle cx="12" cy="12" r="3"/></g>`) // 原图形占满 20，缩到和侧栏开关一样大；线宽放大抵消缩放
	iconCoffee       = compactIcon(coffeeShape)
	iconMemory       = icon(`<rect x="6" y="6" width="12" height="12" rx="2"/><path d="M9.5 9.5h5v5h-5z"/><path d="M9.5 3v3M14.5 3v3M9.5 18v3M14.5 18v3M3 9.5h3M3 14.5h3M18 9.5h3M18 14.5h3"/>`)
	iconSnippets     = compactIcon(`<rect x="4" y="4.5" width="16" height="15" rx="2.5"/><path d="M8 9.25h8M8 12.75h8M8 16.25h5"/>`)
	iconInsertInput  = compactIcon(`<path d="M3.5 12h7.5"/><path d="m8.25 9 2.75 3-2.75 3"/><path d="M13 6.5h5.5a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2H13"/><path d="M16 9.5v5"/>`)
	iconSkill        = compactIcon(`<path d="M12 4.5 13.8 9l4.7 1.8-4.7 1.8L12 17.2l-1.8-4.6-4.7-1.8L10.2 9z"/><path d="M18 15.5v4M16 17.5h4"/>`)
	iconAppearance   = compactIcon(`<circle cx="12" cy="12" r="8.5"/><path d="M12 3.5a8.5 8.5 0 0 1 0 17z" fill="currentColor" stroke="none"/>`)
	iconDice         = icon(`<rect x="4" y="4" width="16" height="16" rx="3"/><circle cx="8.5" cy="8.5" r="1.1" fill="currentColor" stroke="none"/><circle cx="15.5" cy="8.5" r="1.1" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.1" fill="currentColor" stroke="none"/><circle cx="8.5" cy="15.5" r="1.1" fill="currentColor" stroke="none"/><circle cx="15.5" cy="15.5" r="1.1" fill="currentColor" stroke="none"/>`)
	iconPalette      = compactIcon(`<circle cx="13.5" cy="6.5" r="1" fill="currentColor" stroke="none"/><circle cx="17.5" cy="10.5" r="1" fill="currentColor" stroke="none"/><circle cx="8.5" cy="7.5" r="1" fill="currentColor" stroke="none"/><circle cx="6.5" cy="12.5" r="1" fill="currentColor" stroke="none"/><path d="M12 2.5a9.5 9.5 0 0 0 0 19 1.6 1.6 0 0 0 1.6-1.6c0-.4-.15-.78-.4-1.06a1.55 1.55 0 0 1 1.15-2.59h1.9a5.25 5.25 0 0 0 5.25-5.25c0-4.7-4.25-8.5-9.5-8.5Z"/>`)
	iconSun          = compactIcon(`<circle cx="12" cy="12" r="4"/><path d="M12 3.5v2M12 18.5v2M3.5 12h2M18.5 12h2M6 6l1.4 1.4M16.6 16.6 18 18M18 6l-1.4 1.4M7.4 16.6 6 18"/>`)
	iconMoon         = compactIcon(`<path d="M19 14.5A7.5 7.5 0 1 1 9.5 5a6 6 0 0 0 9.5 9.5z"/>`)
	iconSlash        = compactIcon(`<rect x="3.5" y="3.5" width="17" height="17" rx="4"/><path d="M14.5 7.5 9.5 16.5"/>`)
	iconKeyboard     = icon(`<rect x="3" y="6" width="18" height="12" rx="2.5"/><path d="M7 10h.01M10.33 10h.01M13.67 10h.01M17 10h.01M7 14h.01M17 14h.01M10 14h4"/>`)
	iconInfo         = compactIcon(`<circle cx="12" cy="12" r="8.5"/><path d="M12 11v5.5M12 7.75v.01"/>`)
	iconLocate       = compactIcon(`<circle cx="12" cy="12" r="6.75"/><circle cx="12" cy="12" r="1.5" fill="currentColor" stroke="none"/><path d="M12 2.75v3.5M12 17.75v3.5M2.75 12h3.5M17.75 12h3.5"/>`) // 定位当前文件，照 WebStorm 的准星
	iconCollapse     = compactIcon(`<path d="m7.5 4.5 4.5 4.5 4.5-4.5M7.5 19.5l4.5-4.5 4.5 4.5"/>`)
	iconCompact      = compactIcon(`<path d="M3.5 12h6M6.5 9l3 3-3 3M20.5 12h-6M17.5 9l-3 3 3 3"/>`)
	iconCode         = compactIcon(codeShape)
	iconEye          = compactIcon(`<path d="M2.75 12S6 5.75 12 5.75 21.25 12 21.25 12 18 18.25 12 18.25 2.75 12 2.75 12z"/><circle cx="12" cy="12" r="2.75"/>`)
	iconLock         = compactIcon(`<rect x="5" y="11" width="14" height="9" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>`)
	iconMinus        = compactIcon(`<path d="M6 12h12"/>`)
	iconFilter       = compactIcon(`<g transform="translate(0 -0.875)"><path d="M4.25 5.75h15.5l-6 7.25v5.25l-3.5 1.75v-7z"/></g>`) // 侧栏项目列表的「只看运行中」筛选
	iconFilterFilled = svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><g transform="translate(0 -0.875)"><path d="M4.25 5.75h15.5l-6 7.25v5.25l-3.5 1.75v-7z"/></g></svg>`)
	iconPanelLeft    = compactIcon(`<rect x="3.75" y="4.5" width="16.5" height="15" rx="2.5"/><path d="M9.25 4.5v15"/>`)
	iconPanelRight   = compactIcon(`<rect x="3.75" y="4.5" width="16.5" height="15" rx="2.5"/><path d="M14.75 4.5v15"/>`)
	iconBraces       = compactIcon(bracesShape)
	// 右键菜单：粘贴是剪贴板，全选是四角的选框，向右、向下分栏是从中间分开的窗格，单格的窗格是合并分栏，合并是两条分支汇到一起
	iconPaste      = icon(`<rect x="8.5" y="2.75" width="7" height="3.5" rx="1"/><path d="M15.5 4.5h1.75A1.75 1.75 0 0 1 19 6.25v13A1.75 1.75 0 0 1 17.25 21H6.75A1.75 1.75 0 0 1 5 19.25v-13A1.75 1.75 0 0 1 6.75 4.5H8.5"/>`)
	iconSelectAll  = icon(`<path d="M4.5 8.5v-2a2 2 0 0 1 2-2h2M15.5 4.5h2a2 2 0 0 1 2 2v2M19.5 15.5v2a2 2 0 0 1-2 2h-2M8.5 19.5h-2a2 2 0 0 1-2-2v-2"/><path d="M8.5 9.5h7M8.5 12h7M8.5 14.5h4.5"/>`)
	iconSplitRight = compactIcon(`<rect x="3.75" y="4.5" width="16.5" height="15" rx="2.5"/><path d="M12 4.5v15"/>`)
	iconSplitDown  = compactIcon(`<rect x="3.75" y="4.5" width="16.5" height="15" rx="2.5"/><path d="M3.75 12h16.5"/>`)
	iconPane       = compactIcon(`<rect x="3.75" y="4.5" width="16.5" height="15" rx="2.5"/>`)
	iconMerge      = compactIcon(`<circle cx="7" cy="6" r="2.25"/><circle cx="7" cy="18" r="2.25"/><circle cx="17" cy="15" r="2.25"/><path d="M7 8.25v7.5M7 8.25c0 4 3.5 6.75 7.75 6.75"/>`)
	iconPencil     = compactIcon(`<path d="M15.25 5.25a2.12 2.12 0 0 1 3 3L8.5 18l-4 1 1-4z"/><path d="m13.75 6.75 3 3"/>`)
	iconEraser     = compactIcon(`<path d="M8.5 19.5 4.6 15.6a1.5 1.5 0 0 1 0-2.1l8.9-8.9a1.5 1.5 0 0 1 2.1 0l3.8 3.8a1.5 1.5 0 0 1 0 2.1L11 19.5z"/><path d="M8.5 19.5h11M9.25 8.75l6 6"/>`)
	iconSave       = compactIcon(`<path d="M5.75 4.5h10l3.75 3.75v10a1.25 1.25 0 0 1-1.25 1.25H5.75A1.25 1.25 0 0 1 4.5 18.25V5.75c0-.69.56-1.25 1.25-1.25z"/><path d="M8.5 4.5v4h6v-4M8 19.5v-5.25h8v5.25"/>`)
	// 草稿：写字笔与底线，同手机端 Reicons.edit
	iconScratch = compactIcon(`<path d="M15.25 4.5a2.12 2.12 0 0 1 3 3L8.75 17l-4 1 1-4z"/><path d="m13.75 6 3 3"/><path d="M4.5 20h15"/>`)
	// 机器人：带天线、双耳与双眼轮廓的机器人头像
	iconRole = compactIcon(`<circle cx="12" cy="4.75" r="1"/><path d="M12 5.75V8.5"/><rect x="4.5" y="8.5" width="15" height="11.25" rx="2.5"/><path d="M2.5 14.15h2M19.5 14.15h2M9.25 13.15v2M14.75 13.15v2"/>`)
	// 对话：紧凑满幅实心圆角对话气泡（含三点镂空），与飞书标志在 14px 下保持一致的视觉体量
	iconChat = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="2 2.5 20 19.2"><path fill="currentColor" fill-rule="evenodd" d="M12 2.5C6.477 2.5 2 6.53 2 11.5c0 2.09.79 4.01 2.11 5.54-.21 1.46-.95 2.74-1.86 3.74a.5.5 0 0 0 .37.84c1.99 0 3.79-.67 5.08-1.56 1.33.41 2.78.64 4.3.64 5.523 0 10-4.03 10-9.2S17.523 2.5 12 2.5zM8 10.25a1.25 1.25 0 1 0 0 2.5 1.25 1.25 0 0 0 0-2.5zm4 0a1.25 1.25 0 1 0 0 2.5 1.25 1.25 0 0 0 0-2.5zm4 0a1.25 1.25 0 1 0 0 2.5 1.25 1.25 0 0 0 0-2.5z"/></svg>`))
	// 讨论：前后两个对话气泡，和聊天的单个气泡区分开
	iconDiscussion = compactIcon(`<path d="M4.75 5.75a1.5 1.5 0 0 1 1.5-1.5h8a1.5 1.5 0 0 1 1.5 1.5v5a1.5 1.5 0 0 1-1.5 1.5h-4.5l-3 2.5v-2.5h-.5a1.5 1.5 0 0 1-1.5-1.5z"/><path d="M18.75 9.25a1.5 1.5 0 0 1 .5 1.12v5.13a1.5 1.5 0 0 1-1.5 1.5h-.5v2.5l-3-2.5h-3.5a1.5 1.5 0 0 1-1.38-.9"/>`)
	iconStar       = compactIcon(`<path d="m12 4.25 2.35 4.76 5.25.77-3.8 3.7.9 5.22L12 16.24l-4.7 2.46.9-5.22-3.8-3.7 5.25-.77z"/>`)
	iconStarFilled = svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="m12 4.25 2.35 4.76 5.25.77-3.8 3.7.9 5.22L12 16.24l-4.7 2.46.9-5.22-3.8-3.7 5.25-.77z"/></svg>`)
	iconBookmark   = compactIcon(`<path d="M6.5 4.25h11a1.25 1.25 0 0 1 1.25 1.25v14.75l-6.75-4.25-6.75 4.25V5.5A1.25 1.25 0 0 1 6.5 4.25z"/>`)
	iconPin        = compactIcon(`<path d="M14.5 4.5 19.5 9.5l-2.2 2.2-1.8-.3-3.2 3.2.5 2.4-1.5 1.5-3.3-3.3-3.5 3.5M14.5 4.5 12.3 6.7l.3 1.8-3.2 3.2-2.4-.5L5.5 12.7l3.3 3.3"/>`)
	iconPinBadge   = brandIcon(`M14.7 3.3a1 1 0 0 1 1.4 0l4.6 4.6a1 1 0 0 1 0 1.4l-2 2a1 1 0 0 1-.86.28l-1.3-.2-2.6 2.6.38 1.9a1 1 0 0 1-.27.9l-1.2 1.2a1 1 0 0 1-1.42 0l-2.72-2.72-3.7 3.7a1 1 0 1 1-1.42-1.42l3.7-3.7-2.72-2.72a1 1 0 0 1 0-1.42l1.2-1.2a1 1 0 0 1 .9-.27l1.9.38 2.6-2.6-.2-1.3a1 1 0 0 1 .28-.86z`)
	// 纸飞机直发图标，与手机端 Reicons.send 保持一致
	iconSend = compactIcon(`<path d="M21 3 14.5 21l-3.5-8-8-3.5z"/><path d="M21 3 11 13"/>`)
	// 飞书（Lark）官方三色标志，取自 https://github.com/homarr-labs/dashboard-icons（svg/lark.svg，经 ui.Image 按原色绘制）。
	iconLarkBadge = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="62.16 94.5 407.87 324.19">` +
		`<path fill="#00D6B9" d="M274.18 264.785q.515-.517 1.03-1.027c.685-.688 1.372-1.258 2.056-1.945l1.37-1.372 4.118-4.113 5.598-5.601 4.8-4.797 4.575-4.457 4.796-4.688 4.344-4.344 6.059-6.054c1.14-1.145 2.285-2.29 3.543-3.317 2.168-2.054 4.457-4 6.855-5.828 2.172-1.715 4.344-3.312 6.516-4.914 3.082-2.172 6.398-4.344 9.71-6.285 3.204-1.941 6.63-3.656 10.06-5.371 3.199-1.602 6.515-2.973 9.827-4.23 1.829-.684 3.774-1.372 5.602-2.055.914-.344 1.941-.688 2.856-.914-8.57-33.715-24.227-64.575-45.258-90.86-4.114-5.14-10.399-8.113-17.028-8.113H130.754c-3.203 0-4.457 4-1.945 5.941 59.543 43.66 109.144 99.887 145.03 164.801 0-.226.227-.34.34-.457z"/>` +
		`<path fill="#3370FF" d="M204.79 418.691c90.288 0 169.03-49.828 210.058-123.543 1.488-2.628 2.859-5.257 4.23-7.882q-3.087 6-6.86 11.312l-2.741 3.77c-1.141 1.488-2.399 2.972-3.657 4.457-1.03 1.144-2.058 2.285-3.086 3.316-2.058 2.172-4.343 4.227-6.629 6.172a53 53 0 0 1-3.886 3.2c-1.598 1.144-3.086 2.284-4.684 3.429-1.031.683-2.058 1.371-3.086 1.941-1.144.684-2.172 1.258-3.316 1.942a131 131 0 0 1-6.969 3.543c-2.059.918-4.117 1.828-6.289 2.515-2.285.801-4.57 1.602-6.969 2.285-3.543.914-7.086 1.715-10.742 2.286-2.629.457-5.258.687-8 .914-2.86.23-5.601.23-8.457.23-3.086 0-6.289-.23-9.488-.57a83 83 0 0 1-7.086-1.031c-2.055-.34-4.113-.801-6.168-1.258-1.031-.227-2.176-.57-3.203-.797-2.973-.8-6.055-1.602-9.028-2.516-1.488-.457-2.972-.914-4.457-1.258-2.172-.683-4.457-1.37-6.629-2.058-1.828-.57-3.656-1.14-5.37-1.711q-2.573-.86-5.145-1.715c-1.14-.344-2.285-.8-3.543-1.144-1.371-.457-2.856-1.028-4.227-1.485-1.027-.344-2.058-.687-2.972-1.027-1.942-.688-4-1.488-5.942-2.172-1.144-.457-2.285-.914-3.43-1.258-1.484-.57-3.085-1.144-4.57-1.828-1.601-.687-3.203-1.258-4.8-1.945-1.028-.457-2.06-.797-3.087-1.258-1.257-.57-2.628-1.027-3.886-1.598-1.028-.457-1.942-.8-2.969-1.258l-3.086-1.37c-.914-.344-1.832-.801-2.746-1.145a44 44 0 0 1-2.512-1.14c-.8-.345-1.715-.802-2.515-1.145-.914-.344-1.715-.801-2.512-1.141-1.031-.457-2.172-1.031-3.203-1.484-1.14-.575-2.285-1.032-3.426-1.602-1.258-.574-2.402-1.144-3.66-1.715-1.027-.457-2.055-1.027-3.082-1.484-54.172-26.973-102.172-63.086-143.09-106.746-2.055-2.172-5.71-.684-5.71 2.289l.112 154.398v12.57c0 7.317 3.543 14.06 9.598 18.172 38.172 24.801 83.773 39.543 132.914 39.543z"/>` +
		`<path fill="#133C9A" d="M470.035 201.121c-18.285-9.031-38.86-14.059-60.687-14.059-12.914 0-25.485 1.829-37.371 5.141-1.372.344-2.743.8-4.114 1.258-.914.344-1.941.574-2.855.914-1.945.688-3.774 1.375-5.602 2.059-3.316 1.257-6.629 2.742-9.828 4.23-3.43 1.598-6.742 3.426-10.058 5.371a128 128 0 0 0-9.715 6.285c-2.285 1.602-4.457 3.2-6.512 4.914a154 154 0 0 0-6.86 5.828c-1.14 1.141-2.398 2.172-3.542 3.313l-6.055 6.059-4.344 4.343-4.8 4.684-4.57 4.46-4.802 4.798-11.086 11.086c-.687.687-1.37 1.37-2.058 1.945l-1.028 1.027c-.457.457-1.027 1.028-1.601 1.485-.57.57-1.14 1.031-1.711 1.601a244.4 244.4 0 0 1-49.828 35.313c1.027.457 2.168 1.027 3.199 1.488.8.34 1.715.797 2.512 1.14.8.344 1.715.801 2.515 1.145.801.344 1.602.684 2.516 1.14.914.345 1.828.802 2.742 1.145l3.086 1.371c1.027.457 1.942.801 2.969 1.258 1.258.57 2.629 1.028 3.887 1.598 1.03.46 2.058.8 3.086 1.258 1.601.687 3.199 1.258 4.8 1.945 1.485.57 3.086 1.14 4.57 1.828 1.145.457 2.286.914 3.43 1.258 1.946.684 4 1.484 5.946 2.172a81 81 0 0 1 2.968 1.027c1.371.457 2.856 1.028 4.23 1.485 1.141.343 2.286.8 3.544 1.14q2.567.86 5.14 1.719c1.829.57 3.657 1.14 5.372 1.71 2.171.688 4.457 1.376 6.628 2.06 1.489.457 2.973.914 4.457 1.257 2.973.914 5.942 1.715 9.032 2.512 1.027.344 2.168.574 3.199.8 2.055.458 4.113.915 6.172 1.259 2.398.457 4.683.8 7.082 1.03 3.203.34 6.402.571 9.488.571 2.856 0 5.715 0 8.457-.23 2.63-.227 5.371-.457 8-.914 3.656-.57 7.2-1.371 10.742-2.286 2.399-.683 4.688-1.37 6.973-2.285 2.172-.8 4.227-1.601 6.285-2.515 2.399-1.028 4.684-2.285 6.973-3.543 1.14-.57 2.168-1.258 3.312-1.942 1.028-.687 2.059-1.257 3.086-1.945 1.602-1.027 3.2-2.168 4.684-3.426a52 52 0 0 0 3.887-3.203c2.289-1.941 4.457-4 6.628-6.168 1.032-1.031 2.06-2.172 3.086-3.316 1.258-1.485 2.516-2.969 3.657-4.457.918-1.258 1.828-2.512 2.742-3.77 2.515-3.543 4.8-7.316 6.86-11.199l2.284-4.688 21.145-42.171v.113c6.742-14.742 16.226-28.113 27.656-39.426z"/>` +
		`</svg>`))
	iconPaperclip = compactIcon(`<path d="m18.5 11.25-6.6 6.6a4 4 0 0 1-5.66-5.66l6.95-6.95a2.65 2.65 0 0 1 3.75 3.75l-6.6 6.6a1.32 1.32 0 0 1-1.87-1.87l6.1-6.1"/>`)
	// 两个人：讨论里参与的人（局域网协作）
	iconPeople = compactIcon(`<circle cx="9" cy="8.5" r="3"/><path d="M3.75 19.25a5.25 5.25 0 0 1 10.5 0"/><path d="M15.25 5.6a3 3 0 0 1 0 5.8M17.25 14.3a5.25 5.25 0 0 1 3 4.95"/>`)
	// 两节链：邀请
	iconLink    = compactIcon(`<path d="M10.25 13.75a3.5 3.5 0 0 0 5 0l3-3a3.54 3.54 0 0 0-5-5l-1 1"/><path d="M13.75 10.25a3.5 3.5 0 0 0-5 0l-3 3a3.54 3.54 0 0 0 5 5l1-1"/>`)
	iconAt      = compactIcon(`<circle cx="12" cy="12" r="3.25"/><path d="M15.25 8.75v4.5a2.25 2.25 0 0 0 4.5 0V12a7.75 7.75 0 1 0-3.04 6.15"/>`)
	iconMore    = icon(`<circle cx="6" cy="12" r=".9" fill="currentColor"/><circle cx="12" cy="12" r=".9" fill="currentColor"/><circle cx="18" cy="12" r=".9" fill="currentColor"/>`)
	iconGrip    = icon(`<circle cx="9" cy="6.5" r="1" fill="currentColor"/><circle cx="15" cy="6.5" r="1" fill="currentColor"/><circle cx="9" cy="12" r="1" fill="currentColor"/><circle cx="15" cy="12" r="1" fill="currentColor"/><circle cx="9" cy="17.5" r="1" fill="currentColor"/><circle cx="15" cy="17.5" r="1" fill="currentColor"/>`)
	iconArchive = compactIcon(`<path d="M4.25 5.75h15.5v3.5H4.25zM5.75 9.25v8.5a1.5 1.5 0 0 0 1.5 1.5h9.5a1.5 1.5 0 0 0 1.5-1.5v-8.5M10 12.75h4"/>`)
	iconReply   = compactIcon(`<path d="M9.75 7.25 5 12l4.75 4.75M5.5 12h8.75a4.75 4.75 0 0 1 4.75 4.75v.5"/>`)
	// 时钟加一圈回溯的箭头：以前的会话
	iconHistory = compactIcon(`<path d="M3.75 12a8.25 8.25 0 1 0 2.4-5.8"/><path d="M3.5 4v3.25h3.25"/><path d="M12 7.75V12l2.75 1.75"/>`)
	// 日历加勾选：定时任务，用方形轮廓和「历史」的圆形时钟拉开区分
	iconSchedule = compactIcon(`<rect x="4" y="5.25" width="16" height="15" rx="2.25"/><path d="M8.25 3.75v2.75M15.75 3.75v2.75M4 9.75h16"/><path d="m9.25 15 2 2 3.75-4"/>`)
	// 一个节点分出两个：派发给 worker
	iconTasks   = compactIcon(`<circle cx="6" cy="12" r="2.25"/><circle cx="18" cy="6" r="2.25"/><circle cx="18" cy="18" r="2.25"/><path d="M8.25 12h2.75M11 12V8.5a2.5 2.5 0 0 1 2.5-2.5h2.25M11 12v3.5a2.5 2.5 0 0 0 2.5 2.5h2.25"/>`)
	iconBolt    = compactIcon(`<path d="M13 3.75 5.75 13h5.25l-.75 7.25L18.25 11H13z"/>`)
	iconImport  = compactIcon(`<path d="M12 3.75v10.5M8.25 10.5 12 14.25l3.75-3.75M4.5 15.75v2a2 2 0 0 0 2 2h11a2 2 0 0 0 2-2v-2"/>`)
	iconExport  = compactIcon(`<path d="M12 14.25V3.75M8.25 7.5 12 3.75 15.75 7.5M4.5 15.75v2a2 2 0 0 0 2 2h11a2 2 0 0 0 2-2v-2"/>`)
	iconSliders = compactIcon(`<path d="M4.5 7h15M4.5 12h15M4.5 17h15"/><circle cx="9" cy="7" r="1.75" fill="currentColor"/><circle cx="15" cy="12" r="1.75" fill="currentColor"/><circle cx="10.5" cy="17" r="1.75" fill="currentColor"/>`)

	// agent 色块里的图案，描边加粗才压得住色块
	iconClaude = brandIcon(`m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z`)
	iconCodex  = brandIcon(`M8.086.457a6.105 6.105 0 013.046-.415c1.333.153 2.521.72 3.564 1.7a.117.117 0 00.107.029c1.408-.346 2.762-.224 4.061.366l.063.03.154.076c1.357.703 2.33 1.77 2.918 3.198.278.679.418 1.388.421 2.126a5.655 5.655 0 01-.18 1.631.167.167 0 00.04.155 5.982 5.982 0 011.578 2.891c.385 1.901-.01 3.615-1.183 5.14l-.182.22a6.063 6.063 0 01-2.934 1.851.162.162 0 00-.108.102c-.255.736-.511 1.364-.987 1.992-1.199 1.582-2.962 2.462-4.948 2.451-1.583-.008-2.986-.587-4.21-1.736a.145.145 0 00-.14-.032c-.518.167-1.04.191-1.604.185a5.924 5.924 0 01-2.595-.622 6.058 6.058 0 01-2.146-1.781c-.203-.269-.404-.522-.551-.821a7.74 7.74 0 01-.495-1.283 6.11 6.11 0 01-.017-3.064.166.166 0 00.008-.074.115.115 0 00-.037-.064 5.958 5.958 0 01-1.38-2.202 5.196 5.196 0 01-.333-1.589 6.915 6.915 0 01.188-2.132c.45-1.484 1.309-2.648 2.577-3.493.282-.188.55-.334.802-.438.286-.12.573-.22.861-.304a.129.129 0 00.087-.087A6.016 6.016 0 015.635 2.31C6.315 1.464 7.132.846 8.086.457zm-.804 7.85a.848.848 0 00-1.473.842l1.694 2.965-1.688 2.848a.849.849 0 001.46.864l1.94-3.272a.849.849 0 00.007-.854l-1.94-3.393zm5.446 6.24a.849.849 0 000 1.695h4.848a.849.849 0 000-1.696h-4.848z`) // 取自 @lobehub/icons codex.svg（MIT）
	iconGrok   = brandIcon(`M9.27 15.29l7.978-5.897c.391-.29.95-.177 1.137.272.98 2.369.542 5.215-1.41 7.169-1.951 1.954-4.667 2.382-7.149 1.406l-2.711 1.257c3.889 2.661 8.611 2.003 11.562-.953 2.341-2.344 3.066-5.539 2.388-8.42l.006.007c-.983-4.232.242-5.924 2.75-9.383.06-.082.12-.164.179-.248l-3.301 3.305v-.01L9.267 15.292M7.623 16.723c-2.792-2.67-2.31-6.801.071-9.184 1.761-1.763 4.647-2.483 7.166-1.425l2.705-1.25a7.808 7.808 0 00-1.829-1A8.975 8.975 0 005.984 5.83c-2.533 2.536-3.33 6.436-1.962 9.764 1.022 2.487-.653 4.246-2.34 6.022-.599.63-1.199 1.259-1.682 1.925l7.62-6.815`)
	// OpenCode 标志取自 @lobehub/icons opencode.svg（MIT，与手机端 mobile/lib/ui/brand_paths.dart 同步）
	iconOpenCode = brandIcon(`M16 6H8v12h8V6zm4 16H4V2h16v20z`)

	// 蜂巢格表示 agent 状态，三种形状不靠颜色也能分清：
	// 实心是工作中，空心带圆点是待处理，空心是本轮完成，空心带横线是未恢复
	iconHexFill    = icon(`<path d="` + hexPath + `" fill="currentColor"/>`)
	iconHexAlert   = icon(`<path d="` + hexPath + `" stroke-width="2"/><circle cx="12" cy="12" r="3.25" fill="currentColor" stroke="none"/>`)
	iconHexOutline = icon(`<path d="` + hexPath + `" stroke-width="2"/>`)
	// 空心带一道横线是还没恢复：没有进程，切到它时才拉起
	iconHexLost = icon(`<path d="` + hexPath + `" stroke-width="2"/><path d="M8.5 12h7" stroke-width="2"/>`)
	// 实心铃铛照 Orca 标签上的"有没看过的完成"：本轮完成时你不在看这个会话
	iconBell = brandIcon(`M5.25 9A6.75 6.75 0 0 1 12 2.25 6.75 6.75 0 0 1 18.75 9v3.75c0 .526.214 1.03.594 1.407l.53.532a.75.75 0 0 1-.53 1.28H4.656a.75.75 0 0 1-.53-1.28l.53-.532A1.989 1.989 0 0 0 5.25 12.75V9Zm6.75 12a3 3 0 0 0 2.996-2.825.75.75 0 0 0-.748-.8h-4.5a.75.75 0 0 0-.748.8A3 3 0 0 0 12 21Z`)
	// 静止时钟表盘表示后台等待：主会话已空闲，仍有定时或后台任务挂起
	iconClock = compactIcon(`<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 1.75"/>`)
	// 速度仪表盘：Android / iOS 弱网模拟与限速开关（整体下移 1.75 在 24×24 内垂直居中，避免视觉上漂）
	iconGauge = compactIcon(`<g transform="translate(0 1.75)"><path d="M4.25 16.5a8.5 8.5 0 1 1 15.5 0"/><path d="M12 13.5 16 9.5"/><circle cx="12" cy="14" r="1.5"/></g>`)
	// 对话底栏权限模式盾牌（逐项确认、完全访问、自动模式、只读锁定）
	iconShieldCheck = compactIcon(`<path d="M19.5 12.5c0 4.6-3.2 6.9-7.1 8.3a1 1 0 0 1-.8 0c-3.9-1.4-7.1-3.7-7.1-8.3V6a1 1 0 0 1 1-1c2 0 4.4-1.1 6-2.5a1 1 0 0 1 1.3 0c1.6 1.4 4 2.5 6 2.5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>`)
	iconShieldOff   = compactIcon(`<path d="m3.5 3.5 17 17"/><path d="M5.2 5.2A1 1 0 0 0 4.5 6v6.5c0 4.6 3.2 6.9 7.1 8.3a1 1 0 0 0 .8 0c2-.7 3.9-1.7 5.2-3.2"/><path d="M9.6 4.1c.7-.4 1.3-.9 1.9-1.4a1 1 0 0 1 1.3 0c1.6 1.4 4 2.5 6 2.5a1 1 0 0 1 1 1v6.5c0 .5 0 1-.1 1.5"/>`)
	iconShieldHalf  = compactIcon(`<path d="M19.5 12.5c0 4.6-3.2 6.9-7.1 8.3a1 1 0 0 1-.8 0c-3.9-1.4-7.1-3.7-7.1-8.3V6a1 1 0 0 1 1-1c2 0 4.4-1.1 6-2.5a1 1 0 0 1 1.3 0c1.6 1.4 4 2.5 6 2.5a1 1 0 0 1 1 1z"/><path d="M12 20.8V2.6"/>`)
	iconShieldLock  = compactIcon(`<path d="M19.5 12.5c0 4.6-3.2 6.9-7.1 8.3a1 1 0 0 1-.8 0c-3.9-1.4-7.1-3.7-7.1-8.3V6a1 1 0 0 1 1-1c2 0 4.4-1.1 6-2.5a1 1 0 0 1 1.3 0c1.6 1.4 4 2.5 6 2.5a1 1 0 0 1 1 1z"/><rect x="9.5" y="11" width="5" height="4" rx="1"/><path d="M10.75 11V9.75a1.25 1.25 0 0 1 2.5 0V11"/>`)
	// 设备投屏右侧竖栏专用图标（语义直白、视觉体量与描边统一）
	iconDeviceBack   = compactIcon(`<path d="m14.75 5.25-6.5 6.75 6.5 6.75"/>`)
	iconRecents      = compactIcon(`<rect x="4.5" y="9" width="15" height="10.5" rx="2"/><path d="M7 6.5h10M9 4h6"/>`)
	iconCamera       = compactIcon(`<path d="M4.25 8.75a2 2 0 0 1 2-2h2l1.25-2h5l1.25 2h2a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H6.25a2 2 0 0 1-2-2z"/><circle cx="12" cy="12.75" r="3"/>`)
	iconVideoCamera  = compactIcon(`<rect x="3.75" y="6" width="12" height="12" rx="2"/><path d="m15.75 10.25 4.5-2.75v9l-4.5-2.75z"/>`)
	iconPower        = compactIcon(`<path d="M12 4.25v7.25"/><path d="M7.35 6.85a7 7 0 1 0 9.3 0"/>`)
	iconPhoneLock    = compactIcon(`<rect x="6.5" y="3.5" width="11" height="17" rx="2"/><rect x="9.75" y="11" width="4.5" height="3.75" rx=".75"/><path d="M10.75 11v-1.25a1.25 1.25 0 0 1 2.5 0V11"/>`)
	iconRotateScreen = compactIcon(`<rect x="7" y="7.25" width="12.25" height="12.25" rx="2"/><path d="M4.75 11.25V8.25a3.5 3.5 0 0 1 3.5-3.5h2"/><path d="m8.5 3 2 1.75-2 1.75"/>`)
	// 折叠屏姿态图标（1:1 对齐 Claude 模拟器：竖折书本 / 横折笔记本，随旋转自动切换）
	iconFoldClosedV = compactIcon(`<rect x="7" y="3.5" width="10" height="17" rx="2.25"/><path d="M9.75 3.5v17"/>`)
	iconFoldHalfV   = compactIcon(`<path d="M4.25 5.5 12 7.25 19.75 5.5v13L12 16.75 4.25 18.5z"/><path d="M12 7.25v9.5"/>`)
	iconFoldOpenV   = compactIcon(`<rect x="3.5" y="5.5" width="17" height="13" rx="2.25"/><path d="M12 5.5v2.2M12 16.3v2.2"/>`)
	iconFoldClosedH = compactIcon(`<rect x="3.5" y="7" width="17" height="10" rx="2.25"/><path d="M3.5 9.75h17"/>`)
	iconFoldHalfH   = compactIcon(`<path d="M5.5 4.25 7.25 12 5.5 19.75h13L16.75 12 18.5 4.25z"/><path d="M7.25 12h9.5"/>`)
	iconFoldOpenH   = compactIcon(`<rect x="5.5" y="3.5" width="13" height="17" rx="2.25"/><path d="M5.5 12h2.2M16.3 12h2.2"/>`)
	iconFitWindow   = compactIcon(`<rect x="3.75" y="4.75" width="16.5" height="14.5" rx="2"/><path d="M10.5 11.25 7.25 8m0 0h2.5m-2.5 0v2.5M13.5 12.75 16.75 16m0 0h-2.5m2.5 0v-2.5"/>`)
	iconMoreCircle  = compactIcon(`<circle cx="12" cy="12" r="8.75"/><circle cx="8.5" cy="12" r="1.05" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.05" fill="currentColor" stroke="none"/><circle cx="15.5" cy="12" r="1.05" fill="currentColor" stroke="none"/>`)
	// 息屏休眠图标：实心弯月配休眠 Zz 符号
	iconMoonZzz = brandIcon(`M11.6 7.5a6.4 6.4 0 1 0 6.6 8.3 5.1 5.1 0 0 1-6.6-8.3ZM15 4.5h3.8v.9l-2.4 2.7h2.5v1H15v-.9l2.4-2.7H15v-1Zm3.6 5.1h2.9v.8l-1.7 1.9h1.8v.8h-3v-.8l1.7-1.9h-1.7v-.8Z`)
	// AI 控制中星芒图标（对齐 SF Symbols sparkles 视觉体量）
	iconSparkles = brandIcon(`M10.5 2.5c.35 3.6 2.4 5.65 6 6-3.6.35-5.65 2.4-6 6-.35-3.6-2.4-5.65-6-6 3.6-.35 5.65-2.4 6-6ZM18.5 13c.2 1.8 1.2 2.8 3 3-1.8.2-2.8 1.2-3 3-.2-1.8-1.2-2.8-3-3 1.8-.2 2.8-1.2 3-3ZM17.5 3.5c.14 1.25.85 1.96 2.1 2.1-1.25.14-1.96.85-2.1 2.1-.14-1.25-.85-1.96-2.1-2.1 1.25-.14 1.96-.85 2.1-2.1Z`)
	// AI 模拟鼠标指针：圆角箭头主体填充 + 白色描边双层叠绘，尖端精确落在 (4.14, 4.14)
	iconAIPointerFill    = svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" d="M4.037 4.688C3.956 4.502 3.998 4.285 4.141 4.141C4.285 3.998 4.502 3.956 4.688 4.037L20.688 10.537C20.888 10.618 21.013 10.818 20.998 11.033C20.984 11.248 20.834 11.430 20.625 11.484L14.501 13.064C13.796 13.245 13.246 13.795 13.063 14.499L11.484 20.625C11.430 20.834 11.248 20.984 11.033 20.998C10.818 21.013 10.618 20.888 10.537 20.688Z"/></svg>`)
	iconAIPointerOutline = svgOf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linecap="round" stroke-linejoin="round"><path d="M4.037 4.688C3.956 4.502 3.998 4.285 4.141 4.141C4.285 3.998 4.502 3.956 4.688 4.037L20.688 10.537C20.888 10.618 21.013 10.818 20.998 11.033C20.984 11.248 20.834 11.430 20.625 11.484L14.501 13.064C13.796 13.245 13.246 13.795 13.063 14.499L11.484 20.625C11.430 20.834 11.248 20.984 11.033 20.998C10.818 21.013 10.618 20.888 10.537 20.688Z"/></svg>`)
)
