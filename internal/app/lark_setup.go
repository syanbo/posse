package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

const (
	larkSetupAuthIdle     = ""
	larkSetupAuthStarting = "starting"
	larkSetupAuthWaiting  = "waiting"
	larkSetupAuthDone     = "done"
	larkSetupAuthExpired  = "expired"
	larkSetupAuthError    = "error"

	larkCLIInstallCmd = "npm install -g @larksuite/cli"
	feishuConsoleURL  = "https://open.feishu.cn/app"
)

// larkSetupState 保存 3 步飞书个人/应用引导弹窗与详情页轮换/验收的纯内存状态；
// 严禁落盘到 saveState，关闭或提交后立即清空 App Secret。
type larkSetupState struct {
	open    bool
	botMode bool // false=飞书个人引导 | true=飞书应用（Bot）引导
	gen     uint64
	step    int // 1..3
	scroll  *ui.ScrollState
	rev     *ui.Signal[uint64]

	// Step 1：环境自检与团队共享应用导入
	doctorLoading     bool
	doctorLoaded      bool
	doctorErr         string
	doctor            lark.SetupDoctorResult
	snippetOpen       bool
	snippetText       string
	snippetErr        string
	profileName       string
	appID             string
	appSecret         string
	brand             string
	strictProfileUser bool
	importing         bool
	importDone        bool
	importReused      bool
	importErr         string

	// Step 2：精准 --scope 流式 OAuth 授权
	authState        string
	authGen          uint64
	authCancel       context.CancelFunc
	authURL          string
	authUserCode     string
	authQR           *ui.Bitmap
	showQR           bool
	scopesExpanded   bool
	authOwnerID      string
	missingAppScopes []string
	missingScopes    []string
	scopeCheckErr    string
	refreshIssued    bool
	authErr          string
	draftBotID       string
	savingDraft      bool

	// Step 3：真实会话与角色安全绑定
	chatFilter        string
	chatScroll        *ui.ScrollState
	selectedChatID    string
	roleMode          int // 0=新建专用角色 | 1=复用已有全局角色
	existingRoleID    string
	createdRoleID     string // 半成功重试时复用已建专用角色，避免撞同名冲突
	newRoleName       string
	newRoleAgent      string
	newRolePerm       string // store.BotPermReadOnly | store.BotPermAsk
	outboundMode      string // lark.OutboundDraft | lark.OutboundAuto
	styleSkeletonDone bool
	styleSkeletonErr  string
	savingBind        bool
	bindErr           string

	// Bot 引导 Step 2/3：开放平台核对、保存启用与长连接实时验收
	botName          string
	botRoleID        string
	botWorkspaceID   string
	botTriggerPolicy string
	botSaving        bool
	botSaveErr       string
	botSavedID       string

	// Phase 2：详情页重授权、Secret 轮换与 Bot 测试卡验收状态
	reauthOnly      bool
	rotateBotID     string
	rotateProfile   string
	rotateAppID     string
	rotateBrand     string
	rotateSecret    string
	rotateBusy      bool
	rotateErr       string
	rotateDoneBotID string
	testCardSending string
	testCardErr     string
}

func (s *larkSetupState) setupSig() *ui.Signal[uint64] {
	if s.rev == nil {
		s.rev = ui.NewSignal(uint64(1))
	}
	return s.rev
}

func (a *app) markLarkSetupDirty() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.lark.setup.setupSig().Update(func(n uint64) uint64 { return n + 1 })
}

func (a *app) openLarkSetupWizard() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.cancelLarkSetupAuth()
	s := &owner.lark.setup
	prevRev := s.rev
	*s = larkSetupState{
		open:         true,
		gen:          s.gen + 1,
		step:         1,
		scroll:       ui.NewScrollState(),
		chatScroll:   ui.NewScrollState(),
		rev:          prevRev,
		brand:        "feishu",
		roleMode:     0,
		newRoleAgent: owner.preferredExternalROAgent(),
		newRolePerm:  store.BotPermReadOnly,
		outboundMode: lark.OutboundDraft,
	}
	if len(owner.roles.list) > 0 {
		s.existingRoleID = owner.roles.list[0].ID
	}
	owner.runLarkSetupDoctor()
	owner.markLarkSetupDirty()
}

// openLarkBotSetupWizard 打开 3 步飞书应用（Bot）引导弹窗：环境与凭证 -> 后台核对与角色 -> 运行中网关实时验收。
func (a *app) openLarkBotSetupWizard() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.cancelLarkSetupAuth()
	s := &owner.lark.setup
	prevRev := s.rev
	defWS := ""
	if len(owner.workspaces) > 0 {
		defWS = owner.workspaces[0].ID
	}
	*s = larkSetupState{
		open:             true,
		botMode:          true,
		gen:              s.gen + 1,
		step:             1,
		scroll:           ui.NewScrollState(),
		chatScroll:       ui.NewScrollState(),
		rev:              prevRev,
		brand:            "feishu",
		botWorkspaceID:   defWS,
		botTriggerPolicy: lark.TriggerSelf,
	}
	owner.runLarkSetupDoctor()
	owner.markLarkSetupDirty()
}

// openLarkSetupReauth 从个人分身详情页直达第 2 步完成一键重新授权（Phase 2）。
func (a *app) openLarkSetupReauth(bot lark.BotConfig) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.cancelLarkSetupAuth()
	s := &owner.lark.setup
	prevRev := s.rev
	*s = larkSetupState{
		open:         true,
		reauthOnly:   true,
		gen:          s.gen + 1,
		step:         2,
		scroll:       ui.NewScrollState(),
		chatScroll:   ui.NewScrollState(),
		rev:          prevRev,
		brand:        "feishu",
		profileName:  bot.Profile,
		importDone:   true,
		draftBotID:   bot.ID,
		roleMode:     0,
		newRoleAgent: owner.preferredExternalROAgent(),
		newRolePerm:  store.BotPermReadOnly,
		outboundMode: lark.OutboundDraft,
	}
	s.doctor.LarkCLIReady = true
	for _, prof := range owner.lark.profiles {
		if prof.Name == bot.Profile {
			s.appID = prof.AppID
			if prof.Brand != "" {
				s.brand = prof.Brand
			}
			break
		}
	}
	owner.runLarkSetupDoctor()
	owner.markLarkSetupDirty()
}

func (a *app) openLarkRotateSecret(bot lark.BotConfig) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	s := &owner.lark.setup
	s.rotateBotID = bot.ID
	s.rotateProfile = bot.Profile
	s.rotateAppID = ""
	s.rotateBrand = "feishu"
	for _, prof := range owner.lark.profiles {
		if prof.Name == bot.Profile {
			s.rotateAppID = prof.AppID
			if strings.TrimSpace(prof.Brand) != "" {
				s.rotateBrand = strings.TrimSpace(prof.Brand)
			}
			break
		}
	}
	s.rotateSecret = ""
	s.rotateErr = ""
	s.rotateDoneBotID = ""
	owner.markRolesDirty()
}

func (a *app) closeLarkRotateSecret() {
	s := &a.lark.setup
	s.rotateBotID = ""
	s.rotateProfile = ""
	s.rotateAppID = ""
	s.rotateBrand = ""
	s.rotateSecret = ""
	s.rotateErr = ""
}

func (a *app) submitLarkRotateSecret() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.rotateBusy {
		return
	}
	s := &owner.lark.setup
	botID := s.rotateBotID
	prof := strings.TrimSpace(s.rotateProfile)
	appID := strings.TrimSpace(s.rotateAppID)
	brand := cmp.Or(strings.TrimSpace(s.rotateBrand), "feishu")
	secret := strings.TrimSpace(s.rotateSecret)
	if prof == "" || appID == "" || secret == "" {
		return
	}
	s.rotateBusy = true
	s.rotateErr = ""
	s.rotateSecret = ""
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		var out lark.ImportProfileResult
		err := owner.c.Call(ctx, "lark.setup.importProfile", lark.ImportProfileParams{
			ProfileName: prof,
			AppID:       appID,
			AppSecret:   secret,
			Brand:       brand,
			Mode:        "rotate",
		}, &out)
		cancel()
		secret = ""
		owner.update(func() {
			st := &owner.lark.setup
			st.rotateBusy = false
			if err != nil {
				st.rotateErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			st.rotateErr = ""
			st.rotateBotID = ""
			st.rotateDoneBotID = botID
			owner.loadLark()
			owner.markRolesDirty()
		})
	}()
}

func (a *app) sendLarkBotTestCard(botID string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.testCardSending != "" {
		return
	}
	s := &owner.lark.setup
	s.testCardSending = botID
	s.testCardErr = ""
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out struct {
			Sent      bool   `json:"sent"`
			MessageID string `json:"messageId"`
		}
		err := owner.c.Call(ctx, "lark.bots.testCard", map[string]any{"botId": botID}, &out)
		cancel()
		owner.update(func() {
			st := &owner.lark.setup
			st.testCardSending = ""
			if err != nil {
				st.testCardErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			st.testCardErr = ""
			owner.loadLark()
			owner.markRolesDirty()
		})
	}()
}

func (a *app) closeLarkSetupWizard() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.cancelLarkSetupAuth()
	s := &owner.lark.setup
	wasAuthed := s.authState == larkSetupAuthDone
	s.open = false
	s.botMode = false
	s.reauthOnly = false
	s.appSecret = ""
	s.rotateSecret = ""
	s.rotateBotID = ""
	s.rotateBrand = ""
	s.authQR = nil
	s.authURL = ""
	s.snippetText = ""
	if wasAuthed || s.botSavedID != "" {
		owner.loadLark()
	}
	owner.markLarkSetupDirty()
}

// resetLarkSetupAuthAndDraft 在第 1 步更换 Profile 或 AppID 时统一重置第 2/3 步授权与草稿连接态，防止跨 Profile 串状态。
func (a *app) resetLarkSetupAuthAndDraft() {
	a.cancelLarkSetupAuth()
	s := &a.lark.setup
	s.authState = larkSetupAuthIdle
	s.authURL = ""
	s.authUserCode = ""
	s.authQR = nil
	s.scopesExpanded = false
	s.authOwnerID = ""
	s.missingAppScopes = nil
	s.missingScopes = nil
	s.scopeCheckErr = ""
	s.refreshIssued = false
	s.authErr = ""
	s.draftBotID = ""
	s.createdRoleID = ""
	s.selectedChatID = ""
	s.bindErr = ""
	s.botSavedID = ""
	s.botSaveErr = ""
}

func (a *app) cancelLarkSetupAuth() {
	s := &a.lark.setup
	s.authGen++
	if s.authCancel != nil {
		s.authCancel()
		s.authCancel = nil
	}
	if s.authState == larkSetupAuthStarting || s.authState == larkSetupAuthWaiting {
		s.authState = larkSetupAuthIdle
	}
}

func (a *app) preferredExternalROAgent() string {
	for _, cand := range []string{"claude", "antigravity"} {
		if slices.Contains(a.installedAgents(), cand) && !slices.Contains(a.disabled, cand) {
			return cand
		}
	}
	return "claude"
}

func (a *app) uniqueLarkSetupRoleName(base string) string {
	base = cmp.Or(strings.TrimSpace(base), "personal-assistant")
	used := map[string]bool{}
	for _, r := range a.roles.list {
		used[strings.ToLower(strings.TrimSpace(r.Name))] = true
	}
	if !used[strings.ToLower(base)] {
		return base
	}
	for i := 2; i < 100; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[strings.ToLower(cand)] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix()%1000)
}

func (a *app) setupStep1Done() bool {
	s := &a.lark.setup
	return s.doctor.LarkCLIReady && s.importDone && strings.TrimSpace(s.profileName) != ""
}

func (a *app) setupStep2Done() bool {
	s := &a.lark.setup
	if s.botMode {
		return s.botSavedID != ""
	}
	// Fail-Closed：存在 ScopeCheckErr 或缺少任意必需 Scope，或草稿连接未落盘，均禁止进入第 3 步。
	return s.authState == larkSetupAuthDone && s.scopeCheckErr == "" && len(s.missingScopes) == 0 && s.draftBotID != ""
}

func (a *app) setupMaxUnlockedStep() int {
	if !a.setupStep1Done() {
		return 1
	}
	if !a.setupStep2Done() {
		return 2
	}
	return 3
}

type larkSetupRoleCheck struct {
	agentName          string
	perm               string
	sandbox            string
	codexROBlocked     bool
	codexUnsafeBlocked bool
	codexAutoBlocked   bool
	autoNoStopSlop     bool
	blocked            bool
}

func (a *app) setupRoleGuard() larkSetupRoleCheck {
	s := &a.lark.setup
	var ag, rawPerm, rawSandbox string
	if s.roleMode == 1 {
		if r := a.findGlobalRole(s.existingRoleID); r != nil {
			ag = agent.NormalizeName(r.Agent)
			rawPerm = r.Permission
			rawSandbox = r.Sandbox
		}
	} else {
		ag = agent.NormalizeName(s.newRoleAgent)
		rawPerm = s.newRolePerm
		if ag == "codex" && rawPerm == store.BotPermAsk {
			rawSandbox = agent.SandboxWorkspace
		}
	}
	pol := agent.EffectivePolicy(rawPerm, rawSandbox, "", "", "")
	codexRO := (pol.Permission == store.BotPermReadOnly || pol.Sandbox == agent.SandboxReadOnly) && ag != "" && !agent.SupportsExternalReadOnly(ag)
	codexUnsafe := ag == "codex" && !codexRO && (pol.Permission != store.BotPermAsk || pol.Sandbox != agent.SandboxWorkspace)
	codexAuto := ag == "codex" && s.outboundMode == lark.OutboundAuto
	autoNoStopSlop := s.outboundMode == lark.OutboundAuto && !s.doctor.StyleStatus.StopSlopReady
	return larkSetupRoleCheck{
		agentName:          ag,
		perm:               pol.Permission,
		sandbox:            pol.Sandbox,
		codexROBlocked:     codexRO,
		codexUnsafeBlocked: codexUnsafe,
		codexAutoBlocked:   codexAuto,
		autoNoStopSlop:     autoNoStopSlop,
		blocked:            codexRO || codexUnsafe || codexAuto,
	}
}

func (a *app) runLarkSetupDoctor() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.doctorLoading {
		return
	}
	owner.lark.setup.doctorLoading = true
	owner.lark.setup.doctorErr = ""
	profile := strings.TrimSpace(owner.lark.setup.profileName)
	gen := owner.lark.setup.gen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var out lark.SetupDoctorResult
		err := owner.c.Call(ctx, "lark.setup.doctor", map[string]any{"profile": profile}, &out)
		cancel()
		owner.update(func() {
			s := &owner.lark.setup
			if s.gen != gen {
				return
			}
			s.doctorLoading = false
			s.doctorLoaded = true
			if err != nil {
				s.doctorErr = errtext.Text(err)
				owner.markLarkSetupDirty()
				return
			}
			s.doctorErr = ""
			s.doctor = out
			if out.StyleStatus.StyleExists {
				s.styleSkeletonDone = true
			}
			owner.markLarkSetupDirty()
		})
	}()
}

func (a *app) applyLarkSetupSnippet() {
	s := &a.lark.setup
	snip, err := lark.ParseTeamProfileSnippet(s.snippetText)
	if err != nil {
		s.snippetErr = errtext.Text(err)
		return
	}
	s.snippetErr = ""
	s.profileName = snip.ProfileName
	s.appID = snip.AppID
	s.brand = snip.Brand
	s.snippetOpen = false
	s.importDone = false
	s.importErr = ""
	a.resetLarkSetupAuthAndDraft()
	if strings.TrimSpace(s.newRoleName) == "" && snip.DisplayName != "" {
		s.newRoleName = snip.DisplayName
	}
}

func (a *app) submitLarkSetupImport() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.importing {
		return
	}
	s := &owner.lark.setup
	prof := strings.TrimSpace(s.profileName)
	appID := strings.TrimSpace(s.appID)
	secret := strings.TrimSpace(s.appSecret)
	brand := cmp.Or(strings.TrimSpace(s.brand), "feishu")
	strictUser := s.strictProfileUser && !s.botMode
	gen := s.gen

	s.importing = true
	s.importErr = ""
	// 立刻清空界面态中的明文密钥，防止停留内存或误入后续状态刷新。
	s.appSecret = ""
	owner.markLarkSetupDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		var out lark.ImportProfileResult
		err := owner.c.Call(ctx, "lark.setup.importProfile", lark.ImportProfileParams{
			ProfileName:       prof,
			AppID:             appID,
			AppSecret:         secret,
			Brand:             brand,
			Mode:              "add",
			StrictProfileUser: strictUser,
		}, &out)
		cancel()
		secret = ""
		owner.update(func() {
			st := &owner.lark.setup
			if st.gen != gen {
				return
			}
			st.importing = false
			if err != nil {
				st.importErr = errtext.Text(err)
				owner.markLarkSetupDirty()
				return
			}
			st.importErr = ""
			st.importDone = true
			st.importReused = out.Reused
			st.profileName = out.ProfileName
			st.appID = out.AppID
			owner.resetLarkSetupAuthAndDraft()
			owner.loadLark()
			owner.markRolesDirty()
		})
	}()
}

func (a *app) startLarkSetupAuth(openCtx *ui.Context, autoOpenBrowser bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	s := &owner.lark.setup
	profile := strings.TrimSpace(s.profileName)
	if profile == "" {
		return
	}
	owner.cancelLarkSetupAuth()

	s.authGen++
	authGen := s.authGen
	wizGen := s.gen
	s.authState = larkSetupAuthStarting
	s.authErr = ""
	s.scopeCheckErr = ""
	s.authURL = ""
	s.authUserCode = ""
	s.authQR = nil
	s.missingScopes = nil
	s.missingAppScopes = nil
	ctx, cancel := context.WithCancel(context.Background())
	s.authCancel = cancel
	owner.markLarkSetupDirty()

	go func() {
		defer cancel()
		var startRes lark.AuthStartResult
		conn, br, err := owner.c.Open(ctx, "lark.setup.auth", map[string]any{"profile": profile}, &startRes)
		if err != nil {
			owner.update(func() {
				st := &owner.lark.setup
				if st.gen != wizGen || st.authGen != authGen {
					return
				}
				st.authState = larkSetupAuthError
				st.authErr = errtext.Text(err)
				owner.markLarkSetupDirty()
			})
			return
		}
		defer conn.Close()

		doneWatch := make(chan struct{})
		defer close(doneWatch)
		go func() {
			select {
			case <-ctx.Done():
				_ = conn.Close()
			case <-doneWatch:
			}
		}()

		var qrBM *ui.Bitmap
		if startRes.VerificationURL != "" {
			if img, qerr := qrImage(startRes.VerificationURL); qerr == nil {
				qrBM = ui.NewBitmap(img)
			}
		}
		owner.update(func() {
			st := &owner.lark.setup
			if st.gen != wizGen || st.authGen != authGen {
				return
			}
			st.authState = larkSetupAuthWaiting
			st.authURL = startRes.VerificationURL
			st.authUserCode = startRes.UserCode
			st.authQR = qrBM
			st.missingAppScopes = startRes.MissingAppScopes
			owner.markLarkSetupDirty()
			if autoOpenBrowser && openCtx != nil && owner.rolesWindowOpen() && st.open && startRes.VerificationURL != "" {
				openCtx.OpenURL(startRes.VerificationURL)
			}
		})

		type authFrame struct {
			Kind   string                   `json:"kind"`
			Result *lark.AuthCompleteResult `json:"result,omitempty"`
			Error  string                   `json:"error,omitempty"`
		}
		for {
			line, rerr := br.ReadBytes('\n')
			if len(line) > 0 {
				var frame authFrame
				if json.Unmarshal(line, &frame) == nil {
					switch frame.Kind {
					case "waiting":
						continue
					case "done":
						res := frame.Result
						owner.update(func() {
							st := &owner.lark.setup
							if st.gen != wizGen || st.authGen != authGen {
								return
							}
							st.authState = larkSetupAuthDone
							st.authErr = ""
							st.scopeCheckErr = ""
							if res != nil {
								st.authOwnerID = res.OwnerOpenID
								st.missingScopes = res.MissingScopes
								st.scopeCheckErr = res.ScopeCheckErr
								st.refreshIssued = res.RefreshTokenIssued
							}
							owner.markRolesDirty()
							if st.botMode {
								owner.loadLark()
							} else if st.scopeCheckErr == "" && len(st.missingScopes) == 0 {
								owner.loadLark()
								owner.ensureLarkSetupDraftBot(profile)
							}
						})
						return
					case "expired":
						msg := frame.Error
						owner.update(func() {
							st := &owner.lark.setup
							if st.gen != wizGen || st.authGen != authGen {
								return
							}
							st.authState = larkSetupAuthExpired
							st.authErr = errtext.Message(msg)
							owner.markRolesDirty()
						})
						return
					case "error":
						msg := frame.Error
						owner.update(func() {
							st := &owner.lark.setup
							if st.gen != wizGen || st.authGen != authGen {
								return
							}
							st.authState = larkSetupAuthError
							st.authErr = errtext.Message(msg)
							owner.markRolesDirty()
						})
						return
					}
				}
			}
			if rerr != nil {
				if ctx.Err() != nil {
					return
				}
				owner.update(func() {
					st := &owner.lark.setup
					if st.gen != wizGen || st.authGen != authGen {
						return
					}
					if rerr != io.EOF {
						st.authState = larkSetupAuthError
						st.authErr = errtext.Text(rerr)
					} else if st.authState == larkSetupAuthWaiting {
						st.authState = larkSetupAuthExpired
					}
					owner.markRolesDirty()
				})
				return
			}
		}
	}()
}

// ensureLarkSetupDraftBot 在第 2 步授权通过后落盘一份最小个人分身连接拿到 botId，以便第 3 步通过 lark.bots.chats 拉取真实会话。
func (a *app) ensureLarkSetupDraftBot(profile string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.savingDraft {
		return
	}
	s := &owner.lark.setup
	profile = strings.TrimSpace(profile)
	if profile == "" {
		profile = strings.TrimSpace(s.profileName)
	}
	if profile == "" {
		return
	}
	// 若已存在同 profile 的个人分身连接则复用其 botId，避免重复创建。
	for _, b := range owner.lark.bots {
		if b.IsUserMode() && strings.TrimSpace(b.Profile) == profile {
			s.draftBotID = b.ID
			s.authErr = ""
			owner.loadLark()
			owner.loadLarkBotChats(b.ID)
			owner.markRolesDirty()
			return
		}
	}
	s.savingDraft = true
	s.authErr = ""
	wizGen := s.gen
	ownerID := strings.TrimSpace(s.authOwnerID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var saved lark.BotConfig
		err := owner.c.Call(ctx, "lark.bots.save", map[string]any{
			"bot": lark.BotConfig{
				Name:            profile,
				Profile:         profile,
				OwnerOpenID:     ownerID,
				IdentityMode:    lark.IdentityUser,
				PollIntervalSec: lark.DefaultPollIntervalSec,
				Enabled:         true,
			},
			"preserveChats": true,
		}, &saved)
		cancel()
		owner.update(func() {
			st := &owner.lark.setup
			if st.gen != wizGen {
				return
			}
			st.savingDraft = false
			if err != nil {
				st.authErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			st.authErr = ""
			st.draftBotID = saved.ID
			owner.loadLark()
			owner.loadLarkBotChats(saved.ID)
			owner.markRolesDirty()
		})
	}()
}

func (a *app) createLarkSetupStyleSkeleton(m locales.Messages) {
	s := &a.lark.setup
	_, _, err := lark.EnsureStyleProfileSkeleton(s.doctor.StyleStatus.StylePath, m.LarkSetupStyleSkeletonContent())
	if err != nil {
		s.styleSkeletonErr = errtext.Text(err)
		return
	}
	s.styleSkeletonErr = ""
	s.styleSkeletonDone = true
	a.loadLarkStyleStatus()
}

func (a *app) finishLarkSetup(bindChat bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.savingBind {
		return
	}
	s := &owner.lark.setup
	if s.draftBotID == "" {
		return
	}
	if !bindChat {
		botID := s.draftBotID
		owner.closeLarkSetupWizard()
		owner.lark.selectedBotID = botID
		owner.loadLark()
		owner.markRolesDirty()
		return
	}
	guard := owner.setupRoleGuard()
	if guard.blocked {
		return
	}
	chatID := strings.TrimSpace(s.selectedChatID)
	if chatID == "" && len(owner.lark.chatList) > 0 {
		chatID = owner.lark.chatList[0].ChatID
	}
	if chatID == "" {
		owner.finishLarkSetup(false)
		return
	}
	var chatMeta lark.ChatInfo
	for _, ch := range owner.lark.chatList {
		if ch.ChatID == chatID {
			chatMeta = ch
			break
		}
	}

	s.savingBind = true
	s.bindErr = ""
	wizGen := s.gen
	botID := s.draftBotID
	roleMode := s.roleMode
	existingRoleID := strings.TrimSpace(s.existingRoleID)
	createdRoleID := strings.TrimSpace(s.createdRoleID)
	newRoleName := strings.TrimSpace(s.newRoleName)
	if newRoleName == "" {
		newRoleName = owner.uniqueLarkSetupRoleName(s.profileName + "-assistant")
	}
	newRoleAgent := agent.NormalizeName(s.newRoleAgent)
	newRolePerm := s.newRolePerm
	outbound := s.outboundMode
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		targetRoleID := existingRoleID
		if roleMode == 0 {
			sandbox := ""
			if newRoleAgent == "codex" && newRolePerm == store.BotPermAsk {
				sandbox = agent.SandboxWorkspace
			}
			roleParams := map[string]any{
				"name":       newRoleName,
				"agent":      newRoleAgent,
				"permission": newRolePerm,
				"sandbox":    sandbox,
			}
			// 若上次 chat.save 失败已创建专用角色，重试时按 ID 原地更新而非撞同名冲突。
			if createdRoleID != "" {
				roleParams["id"] = createdRoleID
			}
			var savedRole store.Bot
			err := owner.c.Call(ctx, "bot.save", roleParams, &savedRole)
			if err != nil {
				owner.update(func() {
					st := &owner.lark.setup
					if st.gen != wizGen {
						return
					}
					st.savingBind = false
					st.bindErr = errtext.Text(err)
					owner.markRolesDirty()
				})
				return
			}
			targetRoleID = savedRole.ID
			owner.update(func() {
				if owner.lark.setup.gen == wizGen {
					owner.lark.setup.createdRoleID = savedRole.ID
				}
			})
		}

		ov := lark.ChatOverride{
			ChatID:       chatID,
			ChatType:     chatMeta.ChatType,
			Name:         cmp.Or(chatMeta.Name, chatID),
			TargetBotID:  targetRoleID,
			OutboundMode: outbound,
		}
		var savedBot lark.BotConfig
		err := owner.c.Call(ctx, "lark.bots.chat.save", map[string]any{
			"botId":      botID,
			"chat":       ov,
			"createOnly": false,
		}, &savedBot)
		owner.update(func() {
			st := &owner.lark.setup
			if st.gen != wizGen {
				return
			}
			st.savingBind = false
			if err != nil {
				st.bindErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			owner.closeLarkSetupWizard()
			owner.lark.selectedBotID = botID
			owner.loadRoles()
			owner.loadLark()
			owner.markRolesDirty()
		})
	}()
}

// saveLarkBotSetupWizard 保存并启用飞书应用（Bot）连接，进入第 3 步通过运行中网关做长连接与测试卡片验收。
func (a *app) saveLarkBotSetupWizard() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.lark.setup.botSaving {
		return
	}
	s := &owner.lark.setup
	profile := strings.TrimSpace(s.profileName)
	if profile == "" {
		return
	}
	name := cmp.Or(strings.TrimSpace(s.botName), profile)
	trig := cmp.Or(strings.TrimSpace(s.botTriggerPolicy), lark.TriggerSelf)
	bot := lark.BotConfig{
		ID:             s.botSavedID,
		Name:           name,
		Profile:        profile,
		TargetBotID:    strings.TrimSpace(s.botRoleID),
		WorkspaceID:    strings.TrimSpace(s.botWorkspaceID),
		Agent:          "antigravity",
		PermissionMode: lark.PermAsk,
		TriggerPolicy:  trig,
		Enabled:        true,
	}
	if bot.TargetBotID != "" {
		bot.Agent = ""
		bot.PermissionMode = ""
	}
	s.botSaving = true
	s.botSaveErr = ""
	wizGen := s.gen
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved lark.BotConfig
		err := owner.c.Call(ctx, "lark.bots.save", map[string]any{
			"bot":           bot,
			"preserveChats": true,
		}, &saved)
		cancel()
		owner.update(func() {
			st := &owner.lark.setup
			if st.gen != wizGen {
				return
			}
			st.botSaving = false
			if err != nil {
				st.botSaveErr = errtext.Text(err)
				owner.markRolesDirty()
				return
			}
			st.botSaveErr = ""
			st.botSavedID = saved.ID
			st.step = 3
			owner.lark.selectedBotID = saved.ID
			owner.loadLark()
			owner.markRolesDirty()
		})
	}()
}

// larkSetupDialog 渲染 3 步飞书引导模态弹窗（挂在机器人管理窗顶层，支持个人模式与应用模式）。
func (a *app) larkSetupDialog() {
	owner := a.rolesOwner()
	openSig := ui.NewSignal(owner.lark.setup.open)
	ui.Watch(func() [2]uint64 {
		return [2]uint64{owner.sigs.rolesSig().Get(), owner.lark.setup.setupSig().Get()}
	}, func(_, _ [2]uint64) {
		on := owner.lark.setup.open
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	anchoredDialog(openSig, 0.04, func(panel ui.Element) {
		panel.Key("lark-setup-dialog")
		c := ui.Current()
		dialogMotion := ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond, Bounce: 0.12}},
			ExitDuration: 140 * time.Millisecond,
			Opacity:      true,
			Pose:         true,
		})
		panel.Style(
			style.Dynamic(func() style.Attr {
				// 弹窗宽高仅由窗口尺寸与模式决定，避免切步、展开片段/二维码或加载会话时弹窗上下跳动。
				win := c.Size().Get()
				w := min(sz(640), max(win.Width-48, sz(440)))
				top := max(float32(20), min(win.Height*0.04, float32(64)))
				availH := max(sz(320), win.Height-top-24)
				targetH := sz(680)
				if owner.lark.setup.reauthOnly {
					targetH = sz(520)
				}
				return style.Of(style.Width(w), style.Height(min(targetH, availH)))
			}),
			style.MaxWidth(sz(660)),
			dialogMotion,
			style.Enter(style.Of(style.Opacity(0), style.Scale(0.95), style.Translate(0, 10))),
			style.Exit(style.Of(style.Opacity(0), style.Scale(0.96), style.Translate(0, 6))),
		)
		ui.Watch(openSig.Get, func(on, prev bool) {
			s := &owner.lark.setup
			if prev && !on && s.open {
				if s.importing || s.savingBind || s.savingDraft || s.botSaving {
					openSig.Set(true)
					return
				}
				owner.closeLarkSetupWizard()
			}
		})
		// 关闭播放退场动画期间冻结内容修订号，保留画面快照避免闪空。
		contentRev := ui.NewSignal(uint64(0))
		ui.Watch(func() [2]uint64 {
			return [2]uint64{owner.sigs.rolesSig().Get(), owner.lark.setup.setupSig().Get()}
		}, func(_, _ [2]uint64) {
			if owner.lark.setup.open {
				contentRev.Set(contentRev.Peek() + 1)
			}
		})
		type setupDialogKey struct {
			rev    uint64
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() setupDialogKey {
			return setupDialogKey{
				rev:    contentRev.Get(),
				theme:  curTheme(),
				locale: c.Locale(),
			}
		}, func(_ setupDialogKey) {
			owner.larkSetupBody()
		})
	})
}

func larkSetupInputRow(label string, val *string, placeholder, key string, onChange func()) {
	ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
		bodyText(label, style.Width(sz(104)), style.NoShrink(true))
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			in := fieldInput(val, placeholder)
			if key != "" {
				in.Element.Key(key)
			}
			in.OnChange(onChange)
		})
	})
}

func larkSetupPasswordRow(label string, val *string, placeholder, key string, onChange func()) {
	ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
		bodyText(label, style.Width(sz(104)), style.NoShrink(true))
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			in := fieldInput(val, placeholder).Password(true)
			if key != "" {
				in.Element.Key(key)
			}
			in.OnChange(onChange)
		})
	})
}

func (a *app) larkSetupBody() {
	t, p := curPalette()
	m := L()
	s := &a.lark.setup
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}

	// 顶部固定标题与关闭图标按钮
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if s.botMode {
			titleText(m.LarkBotSetupTitle(), fsTitle)
		} else {
			titleText(m.LarkSetupTitle(), fsTitle)
		}
		ui.Spacer()
		iconButton(iconClose, m.CommonClose()).Key("lark-setup-close").Role(ui.RoleButton).Disabled(s.importing || s.savingBind || s.savingDraft || s.botSaving).OnClick(func() {
			a.closeLarkSetupWizard()
		})
	})

	maxStep := a.setupMaxUnlockedStep()
	if !s.reauthOnly {
		stepLabels := []string{m.LarkSetupStep1(), m.LarkSetupStep2(), m.LarkSetupStep3()}
		if s.botMode {
			stepLabels = []string{m.LarkSetupStep1(), m.LarkBotSetupStep2(), m.LarkBotSetupStep3()}
		}
		ui.Row().Style(style.Gap(6), style.NoShrink(true)).Children(func() {
			for idx, lbl := range stepLabels {
				n := idx + 1
				active := s.step == n
				completed := !active && ((n == 1 && a.setupStep1Done()) || (n == 2 && a.setupStep2Done()))
				locked := n > maxStep
				bg := p.fill
				hoverBg := p.fillHi
				fg := style.Palette.Text
				border := style.Transparent
				text := lbl
				weight := fwMedium
				switch {
				case active:
					bg = p.tint
					hoverBg = softHover(t, style.Palette.Accent)
					fg = style.Palette.Accent
					border = softBorder(t, style.Palette.Accent)
					weight = fwBold
				case completed:
					bg = soft(t, p.sage)
					hoverBg = softHover(t, p.sage)
					fg = p.sage
					text = "✓ " + lbl
				case locked:
					fg = p.faint
				}
				attrs := []style.Attr{
					style.Grow(1), style.Padding(6, 12), style.Radius(rControl), style.Background(bg),
					style.BorderWidth(hairline), style.BorderColor(border),
					style.Align(style.Center), style.Justify(style.Center),
					hoverColorTransition,
				}
				if locked {
					attrs = append(attrs, ui.LiveOpacity(0.48))
				} else if !active {
					attrs = append(attrs, style.Hover(style.Background(hoverBg)))
				}
				chip := ui.Row().Key(fmt.Sprint("lark-setup-step-", n)).Style(attrs...)
				chip.Children(func() {
					smallText(text, fg, style.FontWeight(style.Weight(weight)), style.SingleLine(true))
				})
				if !locked {
					pressable(chip).OnClick(func() {
						if n == 2 && s.botMode && strings.TrimSpace(s.botName) == "" {
							s.botName = strings.TrimSpace(s.profileName)
						}
						s.step = n
						if !s.botMode && n == 3 && s.draftBotID != "" && !a.lark.chatListLoaded && !a.lark.chatListLoading {
							a.loadLarkBotChats(s.draftBotID)
						}
						a.markLarkSetupDirty()
					})
				}
			}
		})
	}

	// 中间主体占满固定弹窗剩余高度，滚动条贴弹窗右边缘
	ui.ScrollView().Key(fmt.Sprint("lark-setup-scroll-", s.gen, "-", s.step)).TrackScroll(s.scroll).Style(
		style.Margin(0, -dialogPad),
		style.Grow(1),
		style.Basis(0),
		style.MinHeight(0),
	).Children(func() {
		ui.Column().Style(style.Gap(12), style.Padding(2, dialogPad, 4, dialogPad)).Children(func() {
			switch s.step {
			case 1:
				a.larkSetupStep1View(m, p)
			case 2:
				if s.botMode {
					a.larkBotSetupStep2View(m, p)
				} else {
					a.larkSetupStep2View(m, p)
				}
			default:
				if s.botMode {
					a.larkBotSetupStep3View(m, p)
				} else {
					a.larkSetupStep3View(m, p)
				}
			}
		})
	})

	// 底部固定导航栏（全行统一 28px 按钮高度）
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if s.botMode && s.step == 1 {
			pressable(textButton(m.LarkBotSetupAdvancedForm())).Key("lark-bot-setup-advanced").Disabled(s.importing || s.botSaving).OnClick(func() {
				a.closeLarkSetupWizard()
				a.startNewLarkBot()
				a.markRolesDirty()
			})
		} else if s.step > 1 && !s.reauthOnly {
			pressable(textButton(m.LarkSetupPrev())).Key("lark-setup-prev").Disabled(s.savingBind || s.savingDraft || s.botSaving).OnClick(func() {
				s.step--
				a.markLarkSetupDirty()
			})
		}
		ui.Spacer()
		switch s.step {
		case 1:
			pressable(accentButton(m.LarkSetupNext())).Key("lark-setup-next").Disabled(!a.setupStep1Done()).OnClick(func() {
				if s.botMode && strings.TrimSpace(s.botName) == "" {
					s.botName = strings.TrimSpace(s.profileName)
				}
				s.step = 2
				a.markLarkSetupDirty()
			})
		case 2:
			if s.botMode {
				lbl := m.LarkBotSetupSaveAndConnect()
				if s.botSaving {
					lbl = m.LarkSetupSaving()
				}
				canSave := !s.botSaving && strings.TrimSpace(s.profileName) != ""
				pressable(accentButton(lbl)).Key("lark-bot-setup-save").Disabled(!canSave).OnClick(func() {
					a.saveLarkBotSetupWizard()
				})
			} else if s.reauthOnly {
				pressable(accentButton(m.LarkSetupReauthDone())).Key("lark-setup-reauth-done").Disabled(!a.setupStep2Done()).OnClick(func() {
					a.closeLarkSetupWizard()
					a.loadLark()
				})
			} else {
				pressable(accentButton(m.LarkSetupNext())).Key("lark-setup-next").Disabled(!a.setupStep2Done()).OnClick(func() {
					s.step = 3
					if s.draftBotID != "" && !a.lark.chatListLoading {
						a.loadLarkBotChats(s.draftBotID)
					}
					a.markLarkSetupDirty()
				})
			}
		case 3:
			if s.botMode {
				st := a.lark.statuses[s.botSavedID]
				if st.TestCardVerified {
					pressable(accentButton(m.LarkSetupReauthDone())).Key("lark-bot-setup-done").OnClick(func() {
						a.closeLarkSetupWizard()
					})
				} else {
					pressable(textButton(m.LarkBotSetupFinishLater())).Key("lark-bot-setup-done").OnClick(func() {
						a.closeLarkSetupWizard()
					})
				}
			} else {
				pressable(textButton(m.LarkSetupSkipBind())).Key("lark-setup-skip-bind").Disabled(s.savingBind).OnClick(func() {
					a.finishLarkSetup(false)
				})
				guard := a.setupRoleGuard()
				finishLabel := m.LarkSetupFinish()
				if s.savingBind {
					finishLabel = m.LarkSetupSaving()
				}
				pressable(accentButton(finishLabel)).Key("lark-setup-finish").Disabled(s.savingBind || guard.blocked || len(a.lark.chatList) == 0).OnClick(func() {
					a.finishLarkSetup(true)
				})
			}
		}
	})
}

func (a *app) larkSetupStep1View(m locales.Messages, p palette) {
	c := ui.Current()
	s := &a.lark.setup

	// 1. 本机依赖自检卡片
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.LarkSetupEnvTitle())
			ui.Spacer()
			pressable(compactButton(m.LarkSetupRecheck())).Disabled(s.doctorLoading).OnClick(func() {
				a.runLarkSetupDoctor()
				a.markLarkSetupDirty()
			})
		})
		if s.doctorErr != "" {
			rolesAlertBox(style.Palette.Danger, s.doctorErr)
		}
		if s.doctorLoading && !s.doctorLoaded {
			mutedText(m.LarkSetupChecking())
		} else {
			if s.doctor.NodeReady {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					bodyText(m.LarkSetupNodeLabel(), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
					smallText(cmp.Or(s.doctor.NodeVersion, s.doctor.NodePath), p.faint, style.Font(monoFont), style.Grow(1), style.Shrink(1), style.SingleLine(true))
					rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
				})
			} else {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						bodyText(m.LarkSetupNodeLabel(), style.FontWeight(style.Weight(fwMedium)))
						mutedText(m.LarkSetupNodeMissing())
					})
					rolesSoftBadge(m.LarkSetupMissingBadge(), p.honey)
				})
			}

			if s.doctor.LarkCLIReady {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					bodyText(m.LarkSetupCliLabel(), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
					smallText(cmp.Or(s.doctor.LarkCLIVersion, s.doctor.LarkCLIPath), p.faint, style.Font(monoFont), style.Grow(1), style.Shrink(1), style.SingleLine(true))
					rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
				})
			} else {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						bodyText(m.LarkSetupCliLabel(), style.FontWeight(style.Weight(fwMedium)))
						mutedText(m.LarkSetupCliMissing())
					})
					rolesSoftBadge(m.LarkSetupMissingBadge(), style.Palette.Danger)
				})
			}

			if !s.doctor.LarkCLIReady {
				ui.Row().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center)).Children(func() {
					smallText(larkCLIInstallCmd, style.Palette.Text, style.Font(monoFont), style.Grow(1), style.Shrink(1), style.SingleLine(true))
					pressable(compactButton(m.LarkSetupCopyCmd())).OnClick(func() {
						writeTextClipboard(larkCLIInstallCmd)
					})
				})
			}
		}
	})

	// 2. 应用凭证导入卡片（个人模式：团队共享应用片段；应用模式：自建飞书应用 + 开放平台入口）
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			if s.botMode {
				rolesFieldLabel(m.LarkBotSetupImportTitle())
				ui.Spacer()
				pressable(compactButton(m.LarkBotSetupOpenConsole())).OnClick(func() {
					c.OpenURL(feishuConsoleURL)
				})
			} else {
				rolesFieldLabel(m.LarkSetupImportTitle())
				ui.Spacer()
				snipBtnLabel := m.LarkSetupPasteSnippet()
				if s.snippetOpen {
					snipBtnLabel = m.LarkSetupHideSnippet()
				}
				pressable(compactButton(snipBtnLabel)).OnClick(func() {
					s.snippetOpen = !s.snippetOpen
					a.markLarkSetupDirty()
				})
			}
		})
		if s.botMode {
			mutedText(m.LarkBotSetupImportHint())
		} else {
			mutedText(m.LarkSetupImportHint())
		}

		if !s.botMode && s.snippetOpen {
			fieldArea(&s.snippetText, m.LarkSetupSnippetPlaceholder(), sz(76)).Key("lark-setup-snippet").OnChange(a.markLarkSetupDirty)
			if s.snippetErr != "" {
				smallText(s.snippetErr, style.Palette.Danger)
			}
			ui.Row().Style(style.Gap(8)).Children(func() {
				ui.Spacer()
				pressable(compactButton(m.LarkSetupApplySnippet())).OnClick(func() {
					a.applyLarkSetupSnippet()
					a.markLarkSetupDirty()
				})
			})
		}

		// 允许直接点选本机已有的 lark-cli profile 复用（带明确标签与当前高亮）
		if len(s.doctor.Profiles) > 0 {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				smallText(m.LarkSetupReuseProfileLabel(), p.faint, style.NoShrink(true))
				for _, prof := range s.doctor.Profiles {
					pr := prof
					selected := s.importDone && s.profileName == pr.Name
					var btn ui.Element
					if selected {
						btn = compactTintButton(pr.Name)
					} else {
						btn = compactButton(pr.Name)
					}
					pressable(btn).Key("lark-setup-reuse-" + pr.Name).OnClick(func() {
						s.profileName = pr.Name
						s.appID = pr.AppID
						if pr.Brand != "" {
							s.brand = pr.Brand
						}
						if s.botMode && strings.TrimSpace(s.botName) == "" {
							s.botName = pr.Name
						}
						s.importDone = true
						s.importReused = true
						s.importErr = ""
						a.resetLarkSetupAuthAndDraft()
						a.markLarkSetupDirty()
					})
				}
			})
		}

		profPlaceholder := "team-user-app"
		if s.botMode {
			profPlaceholder = "my-feishu-bot"
		}
		larkSetupInputRow(m.LarkSetupProfileName(), &s.profileName, profPlaceholder, "lark-setup-profile", func() {
			s.importDone = false
			s.importReused = false
			a.resetLarkSetupAuthAndDraft()
			a.markLarkSetupDirty()
		})
		larkSetupInputRow(m.LarkSetupAppID(), &s.appID, "cli_xxxxxxxxxxxx", "lark-setup-appid", func() {
			s.importDone = false
			s.importReused = false
			a.resetLarkSetupAuthAndDraft()
			a.markLarkSetupDirty()
		})
		larkSetupPasswordRow(m.LarkSetupAppSecret(), &s.appSecret, m.LarkSetupAppSecretPlaceholder(), "lark-setup-secret", func() {
			s.importDone = false
			s.importReused = false
			a.markLarkSetupDirty()
		})

		if !s.botMode {
			ui.Checkbox(ptrSignal(&s.strictProfileUser, a.markLarkSetupDirty), m.LarkSetupStrictProfileCheck()).Key("lark-setup-strict-user")
		}

		if s.importErr != "" {
			rolesAlertBox(style.Palette.Danger, s.importErr)
		}
		if s.importDone {
			msg := m.LarkSetupImportSaved()
			if s.importReused {
				msg = m.LarkSetupImportReused()
			}
			rolesAlertBox(p.sage, msg)
		}

		// 复用已有 profile 时不再在底部「下一步」正上方叠放无用的禁用态写入按钮；
		// 未完成导入前作为当前唯一主 CTA，完成后降为紧凑按钮以免与底栏「下一步」双主按钮冲突。
		if !(s.importDone && s.importReused) {
			canImport := s.doctor.LarkCLIReady && !s.importing && strings.TrimSpace(s.profileName) != "" && strings.TrimSpace(s.appID) != "" && strings.TrimSpace(s.appSecret) != ""
			importLabel := m.LarkSetupImportBtn()
			if s.importing {
				importLabel = m.LarkSetupImporting()
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Spacer()
				var btn ui.Element
				if s.importDone {
					btn = compactButton(importLabel)
				} else {
					btn = accentButton(importLabel)
				}
				pressable(btn).Key("lark-setup-import-btn").Disabled(!canImport).OnClick(func() {
					a.submitLarkSetupImport()
				})
			})
		}
	})
}

func (a *app) larkSetupStep2View(m locales.Messages, p palette) {
	s := &a.lark.setup
	c := ui.Current()

	rolesSectionCard(12, func() {
		rolesFieldLabel(m.LarkSetupAuthTitle())
		mutedText(m.LarkSetupAuthHint())

		if s.authErr != "" {
			rolesAlertBox(style.Palette.Danger, s.authErr)
		}

		switch s.authState {
		case larkSetupAuthDone:
			switch {
			case s.scopeCheckErr != "":
				rolesAlertBox(style.Palette.Danger, m.LarkSetupScopeCheckFailed(s.scopeCheckErr))
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					pressable(accentButton(m.LarkSetupAuthRetry())).OnClick(func() {
						a.startLarkSetupAuth(c, true)
					})
				})
			case len(s.missingScopes) > 0:
				rolesAlertBox(style.Palette.Danger, m.LarkSetupAuthMissingScopes(strings.Join(s.missingScopes, ", ")))
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					pressable(accentButton(m.LarkSetupAuthRetry())).OnClick(func() {
						a.startLarkSetupAuth(c, true)
					})
				})
			case s.draftBotID == "":
				if s.savingDraft {
					mutedText(m.LarkSetupSaving())
				} else {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						pressable(accentButton(m.LarkSetupRetryDraftBot())).OnClick(func() {
							a.ensureLarkSetupDraftBot(s.profileName)
						})
					})
				}
			default:
				rolesAlertBox(p.sage, m.LarkSetupAuthDone())
				if !s.refreshIssued {
					rolesAlertBox(p.honey, m.LarkSetupNoRefreshTokenWarn())
				}
				if s.authOwnerID != "" {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						mutedText(m.LarkSetupAuthOwner(), style.NoShrink(true))
						ui.Spacer()
						smallText(s.authOwnerID, style.Palette.Text, style.Font(monoFont), style.SingleLine(true))
					})
				}
			}

		case larkSetupAuthExpired:
			rolesAlertBox(p.honey, m.LarkSetupAuthExpired())
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				pressable(accentButton(m.LarkSetupAuthRetry())).OnClick(func() {
					a.startLarkSetupAuth(c, true)
				})
			})

		case larkSetupAuthWaiting:
			rolesAlertBox(p.sky, m.LarkSetupAuthWaiting())
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if s.authURL != "" {
					url := s.authURL
					pressable(accentButton(m.LarkSetupOpenBrowser())).OnClick(func() {
						c.OpenURL(url)
					})
				}
				qrLbl := m.LarkSetupShowQR()
				if s.showQR {
					qrLbl = m.LarkSetupHideQR()
				}
				pressable(textButton(qrLbl)).OnClick(func() {
					s.showQR = !s.showQR
					a.markLarkSetupDirty()
				})
				pressable(textButton(m.LarkSetupAuthCancel())).OnClick(func() {
					a.cancelLarkSetupAuth()
					a.markLarkSetupDirty()
				})
			})
			if s.showQR && s.authQR != nil {
				ui.Column().Style(style.Padding(8, 0), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Box().Style(
						style.Width(sz(192)), style.Height(sz(192)), style.NoShrink(true),
						style.Radius(rControl), style.Background(white),
						style.BorderWidth(hairline), style.BorderColor(style.Palette.Border),
						style.Align(style.Center), style.Justify(style.Center),
					).Children(func() {
						ui.Image(s.authQR).Style(style.Width(sz(172)), style.Height(sz(172)))
					})
					if s.authUserCode != "" {
						rolesSoftBadge(m.LarkSetupUserCode(s.authUserCode), p.sky)
					}
				})
			} else if s.authUserCode != "" {
				smallText(m.LarkSetupUserCode(s.authUserCode), style.Palette.Text, style.Font(monoFont))
			}

		default:
			busy := s.authState == larkSetupAuthStarting
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				pressable(accentButton(m.LarkSetupStartAuth())).Key("lark-setup-start-auth").Disabled(busy).OnClick(func() {
					a.startLarkSetupAuth(c, true)
				})
				pressable(textButton(m.LarkSetupShowQR())).Disabled(busy).OnClick(func() {
					s.showQR = true
					a.startLarkSetupAuth(c, false)
				})
			})
		}

		// 必需 User Scope 默认折叠为单行摘要，仅在缺权限报错或用户手动展开时展示完整权限清单。
		hline()
		showScopes := s.scopesExpanded || s.scopeCheckErr != "" || len(s.missingScopes) > 0
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(m.LarkSetupScopesHeading(strconv.Itoa(len(lark.RequiredUserScopes))), p.faint, style.FontWeight(style.Weight(fwMedium)))
			if s.authState == larkSetupAuthDone && s.scopeCheckErr == "" && len(s.missingScopes) == 0 {
				rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
			} else if s.authState == larkSetupAuthDone && (s.scopeCheckErr != "" || len(s.missingScopes) > 0) {
				rolesSoftBadge(m.LarkSetupMissingBadge(), style.Palette.Danger)
			} else {
				rolesSoftBadge(m.LarkSetupScopesPending(), p.faint)
			}
			ui.Spacer()
			toggleLbl := m.DiscChatterExpand()
			if showScopes {
				toggleLbl = m.DiscChatterCollapse()
			}
			pressable(compactButton(toggleLbl)).Key("lark-setup-scopes-toggle").OnClick(func() {
				s.scopesExpanded = !showScopes
				a.markLarkSetupDirty()
			})
		})
		if showScopes {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, sc := range lark.RequiredUserScopes {
					col := p.faint
					if s.authState == larkSetupAuthDone && s.scopeCheckErr == "" {
						if slices.Contains(s.missingScopes, sc) {
							col = style.Palette.Danger
						} else {
							col = p.sage
						}
					}
					rolesSoftBadge(sc, col)
				}
			})
		}
	})
}

func (a *app) larkSetupStep3View(m locales.Messages, p palette) {
	s := &a.lark.setup
	guard := a.setupRoleGuard()
	if s.chatScroll == nil {
		s.chatScroll = ui.NewScrollState()
	}

	if s.bindErr != "" {
		rolesAlertBox(style.Palette.Danger, s.bindErr)
	}

	// 1. 选择真实会话（来自 lark.bots.chats，支持搜索过滤与滚动，不硬截断 8 条）
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.LarkSetupChatTitle())
			ui.Spacer()
			pressable(compactButton(m.LarkRefresh())).Disabled(a.lark.chatListLoading || s.draftBotID == "").OnClick(func() {
				a.loadLarkBotChats(s.draftBotID)
				a.markLarkSetupDirty()
			})
		})
		if a.lark.chatListErr != "" {
			rolesAlertBox(style.Palette.Danger, a.lark.chatListErr)
		}
		if a.lark.chatListLoading {
			mutedText(m.LarkSetupChatLoading())
		} else if len(a.lark.chatList) == 0 {
			mutedText(m.LarkSetupChatEmpty())
		} else {
			if len(a.lark.chatList) > 6 {
				fieldInput(&s.chatFilter, m.LarkSetupChatSearchPlaceholder()).Key("lark-setup-chat-filter").OnChange(a.markLarkSetupDirty)
			}
			q := strings.ToLower(strings.TrimSpace(s.chatFilter))
			filtered := make([]lark.ChatInfo, 0, len(a.lark.chatList))
			for _, ch := range a.lark.chatList {
				if q != "" && !strings.Contains(strings.ToLower(ch.Name), q) && !strings.Contains(strings.ToLower(ch.ChatID), q) {
					continue
				}
				filtered = append(filtered, ch)
			}
			if s.selectedChatID == "" && len(filtered) > 0 {
				s.selectedChatID = filtered[0].ChatID
			}
			// 内层会话列表滚动区向卡片左右内边距（16px）扩齐，滚动条贴卡片右边不压会话行。
			ui.ScrollView().Key("lark-setup-chat-list-scroll").TrackScroll(s.chatScroll).Style(style.MaxHeight(sz(180)), style.Margin(0, -16)).Children(func() {
				ui.Column().Style(style.Gap(6), style.Padding(2, 16)).Children(func() {
					for _, ch := range filtered {
						item := ch
						picked := s.selectedChatID == item.ChatID
						bg := p.fill
						border := style.Transparent
						if picked {
							bg = p.tint
							border = style.Palette.Accent
						}
						row := ui.Row().Key("lark-setup-chat-"+item.ChatID).Style(
							style.Padding(8, 12), style.Gap(8), style.Radius(rSmall),
							style.Background(bg), style.BorderWidth(hairline), style.BorderColor(border),
							style.Align(style.Center),
						)
						row.Children(func() {
							bodyText(cmp.Or(item.Name, item.ChatID), style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.SingleLine(true))
							if item.ChatType == "p2p" {
								rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
							} else {
								rolesSoftBadge(m.LarkChatTypeGroup(), style.Palette.TextMuted)
							}
							smallText(shortChatID(item.ChatID), p.faint, style.Font(monoFont), style.NoShrink(true))
						})
						pressable(row).OnClick(func() {
							s.selectedChatID = item.ChatID
							a.markLarkSetupDirty()
						})
					}
				})
			})
		}

		// 出站模式（默认锁定草稿审核）
		outIdx := 0
		if s.outboundMode == lark.OutboundAuto {
			outIdx = 1
		}
		settingsRow(m.LarkUserOutboundMode(), func() {
			segmented(&outIdx, m.LarkUserOutboundMode(), m.LarkUserOutboundDraft(), m.LarkUserOutboundAuto()).OnChange(func() {
				if outIdx == 1 {
					s.outboundMode = lark.OutboundAuto
				} else {
					s.outboundMode = lark.OutboundDraft
				}
				a.markLarkSetupDirty()
			})
		})
		if guard.autoNoStopSlop {
			rolesAlertBox(p.honey, m.LarkSetupAutoNoStopSlop())
		}
	})

	// 2. 绑定全局角色（默认新建专用角色，不篡改影响其他群的全局角色）
	rolesSectionCard(8, func() {
		rolesFieldLabel(m.LarkSetupRoleTitle())
		segmented(&s.roleMode, m.LarkSetupRoleTitle(), m.LarkSetupRoleNew(), m.LarkSetupRoleExisting()).OnChange(func() {
			if s.roleMode == 1 && s.existingRoleID == "" && len(a.roles.list) > 0 {
				s.existingRoleID = a.roles.list[0].ID
			}
			a.markLarkSetupDirty()
		})

		if s.roleMode == 1 {
			mutedText(m.LarkSetupRoleExistingHint())
			if len(a.roles.list) == 0 {
				mutedText(m.LarkRoleUnbound())
			} else {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, role := range a.roles.list {
						r := role
						var btn ui.Element
						if s.existingRoleID == r.ID {
							btn = compactTintButton(r.Name)
						} else {
							btn = compactButton(r.Name)
						}
						pressable(btn).Key("lark-setup-existing-role-" + r.ID).OnClick(func() {
							s.existingRoleID = r.ID
							a.markLarkSetupDirty()
						})
					}
				})
			}
		} else {
			larkSetupInputRow(m.LarkSetupRoleName(), &s.newRoleName, s.profileName+"-assistant", "lark-setup-new-role-name", a.markLarkSetupDirty)
			agents := []string{"claude", "antigravity", "codex"}
			agIdx := 0
			for i, ag := range agents {
				if ag == s.newRoleAgent {
					agIdx = i
					break
				}
			}
			settingsRow(m.LarkSetupRoleAgent(), func() {
				segmented(&agIdx, m.LarkSetupRoleAgent(), "Claude", "Antigravity", "Codex").OnChange(func() {
					s.newRoleAgent = agents[agIdx]
					a.markLarkSetupDirty()
				})
			})
			permIdx := 0
			if s.newRolePerm == store.BotPermAsk {
				permIdx = 1
			}
			settingsRow(m.LarkSetupRolePerm(), func() {
				segmented(&permIdx, m.LarkSetupRolePerm(), m.BotsPermReadOnly(), m.SettingsPermissionAsk()).OnChange(func() {
					if permIdx == 1 {
						s.newRolePerm = store.BotPermAsk
					} else {
						s.newRolePerm = store.BotPermReadOnly
					}
					a.markLarkSetupDirty()
				})
			})
		}

		// 安全红线实时拦截（与服务端 validateEffectiveLarkBot 完全对齐；绝不提供 skip 或 host 放宽按钮）
		if guard.codexROBlocked || guard.codexUnsafeBlocked {
			if guard.codexROBlocked {
				rolesAlertBox(style.Palette.Danger, m.LarkSetupCodexRoWarn())
			} else {
				rolesAlertBox(style.Palette.Danger, m.LarkSetupCodexUnsafeWarn())
			}
			recAgent := a.preferredExternalROAgent()
			recLabel := "Claude"
			if recAgent == "antigravity" {
				recLabel = "Antigravity"
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				pressable(accentButton(m.LarkSetupFixClaudeRo(recLabel))).Key("lark-setup-fix-ro").OnClick(func() {
					s.roleMode = 0
					s.newRoleAgent = recAgent
					s.newRolePerm = store.BotPermReadOnly
					a.markLarkSetupDirty()
				})
				pressable(textButton(m.LarkSetupFixCodexSafe())).Key("lark-setup-fix-codex-safe").OnClick(func() {
					s.roleMode = 0
					s.newRoleAgent = "codex"
					s.newRolePerm = store.BotPermAsk
					s.outboundMode = lark.OutboundDraft
					a.markLarkSetupDirty()
				})
			})
		}
		if guard.codexAutoBlocked {
			rolesAlertBox(style.Palette.Danger, m.LarkSetupCodexAutoWarn())
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				pressable(accentButton(m.LarkSetupFixDraft())).Key("lark-setup-fix-draft").OnClick(func() {
					s.outboundMode = lark.OutboundDraft
					a.markLarkSetupDirty()
				})
			})
		}
	})

	// 3. 可选增强：仅创建空章节骨架，不写死任何个人习惯
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				rolesFieldLabel(m.LarkSetupStyleTitle())
				if s.doctor.StyleStatus.StopSlopReady {
					smallText(s.doctor.StyleStatus.StopSlopVersion, p.faint, style.Font(monoFont), style.SingleLine(true))
				} else {
					smallText(m.SettingsStyleCheckerLabel()+" · "+m.SettingsStyleCheckerMissing(), p.faint, style.SingleLine(true))
				}
			})
			if s.styleSkeletonDone || s.doctor.StyleStatus.StyleExists {
				rolesSoftBadge(m.LarkSetupStyleSkeletonReady(), p.sage)
			} else {
				pressable(compactButton(m.LarkSetupStyleCreateSkeleton())).OnClick(func() {
					a.createLarkSetupStyleSkeleton(m)
					a.markLarkSetupDirty()
				})
			}
		})
		if s.styleSkeletonErr != "" {
			smallText(s.styleSkeletonErr, style.Palette.Danger)
		}
	})
}

// larkBotSetupStep2View 渲染飞书应用（Bot）引导第 2 步：开放平台 3 项前置核对 + 连接名称、默认角色、工作区与触发策略。
func (a *app) larkBotSetupStep2View(m locales.Messages, p palette) {
	c := ui.Current()
	s := &a.lark.setup

	if s.botSaveErr != "" {
		rolesAlertBox(style.Palette.Danger, s.botSaveErr)
	}

	// 1. 飞书开放平台 3 项前置核对清单
	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.LarkBotSetupChecklistTitle())
			ui.Spacer()
			pressable(compactButton(m.LarkBotSetupOpenConsole())).OnClick(func() {
				c.OpenURL(feishuConsoleURL)
			})
		})
		mutedText(m.LarkBotSetupCheck1())
		mutedText(m.LarkBotSetupCheck2())
		mutedText(m.LarkBotSetupCheck3())
	})

	// 2. 连接名称、默认单聊接待机器人、工作区与触发策略
	rolesSectionCard(12, func() {
		rolesFieldLabel(m.LarkBotSetupConfigTitle())
		larkSetupInputRow(m.LarkFieldName(), &s.botName, cmp.Or(s.profileName, "Keke"), "lark-bot-setup-name", a.markLarkSetupDirty)

		// 默认单聊接待机器人
		ui.Column().Style(style.Gap(6)).Children(func() {
			mutedText(m.LarkBindRole())
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				var noneBtn ui.Element
				if s.botRoleID == "" {
					noneBtn = compactTintButton(m.LarkRoleUnbound())
				} else {
					noneBtn = compactButton(m.LarkRoleUnbound())
				}
				pressable(noneBtn).Key("lark-bot-setup-role-none").OnClick(func() {
					s.botRoleID = ""
					a.markLarkSetupDirty()
				})
				for _, r := range a.roles.list {
					role := r
					var btn ui.Element
					if s.botRoleID == role.ID {
						btn = compactTintButton(role.Name)
					} else {
						btn = compactButton(role.Name)
					}
					pressable(btn).Key("lark-bot-setup-role-" + role.ID).OnClick(func() {
						s.botRoleID = role.ID
						a.markLarkSetupDirty()
					})
				}
			})
		})

		// 默认工作区（最多展示前 6 个常用工作区）
		if len(a.workspaces) > 0 {
			ui.Column().Style(style.Gap(6)).Children(func() {
				mutedText(m.LarkFieldWorkspace())
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					limit := min(len(a.workspaces), 6)
					for i := 0; i < limit; i++ {
						ws := a.workspaces[i]
						lbl := a.larkWorkspaceLabel(m, ws.ID)
						if lbl == "" {
							lbl = ws.Name
						}
						var btn ui.Element
						if s.botWorkspaceID == ws.ID {
							btn = compactTintButton(lbl)
						} else {
							btn = compactButton(lbl)
						}
						pressable(btn).Key("lark-bot-setup-ws-" + ws.ID).OnClick(func() {
							s.botWorkspaceID = ws.ID
							a.markLarkSetupDirty()
						})
					}
				})
			})
		}

		// 触发范围（默认仅主人）
		trigIdx := 0
		switch s.botTriggerPolicy {
		case lark.TriggerAllowlist:
			trigIdx = 1
		case lark.TriggerGroup:
			trigIdx = 2
		}
		settingsRow(m.LarkFieldTrigger(), func() {
			segmented(&trigIdx, m.LarkFieldTrigger(), m.LarkTriggerSelf(), m.LarkTriggerAllowlist(), m.LarkTriggerGroup()).OnChange(func() {
				switch trigIdx {
				case 1:
					s.botTriggerPolicy = lark.TriggerAllowlist
				case 2:
					s.botTriggerPolicy = lark.TriggerGroup
				default:
					s.botTriggerPolicy = lark.TriggerSelf
				}
				a.markLarkSetupDirty()
			})
		})
	})
}

// larkBotSetupStep3View 渲染飞书应用（Bot）引导第 3 步：直接读取运行中网关的实时状态 + 识别主人身份 + 发测试卡片验证回调闭环。
func (a *app) larkBotSetupStep3View(m locales.Messages, p palette) {
	c := ui.Current()
	s := &a.lark.setup

	var bot lark.BotConfig
	for _, b := range a.lark.bots {
		if b.ID == s.botSavedID {
			bot = b
			break
		}
	}
	if bot.ID == "" {
		bot = lark.BotConfig{ID: s.botSavedID, Name: cmp.Or(s.botName, s.profileName), Profile: s.profileName, Enabled: true}
	}
	st := a.lark.statuses[s.botSavedID]
	connOwner := lark.Config{OwnerOpenID: a.lark.owner, Bots: a.lark.bots}.OwnerOpenIDForBot(bot)
	if connOwner == "" {
		connOwner = strings.TrimSpace(s.authOwnerID)
	}

	// 验收期间每 2 秒温和刷新网关实时状态（由 loadLark 回包触发刷新，避免无意义同步重绘）。
	if !st.TestCardVerified && a.c != nil {
		ui.OnCleanup(c.After(2*time.Second, func() {
			a.loadLark()
		}))
	}

	rolesSectionCard(12, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.LarkBotVerifyTitle())
			ui.Spacer()
			pressable(compactButton(m.LarkRefresh())).OnClick(func() {
				a.loadLark()
				a.markLarkSetupDirty()
			})
		})
		mutedText(m.LarkBotSetupVerifyHint())

		if st.LastError != "" {
			rolesAlertBox(style.Palette.Danger, st.LastError)
		}

		// 1. 收消息长连接
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			bodyText(m.LarkBotVerifyMsgStream(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
			if st.MsgReady {
				rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
			} else {
				rolesSoftBadge(m.LarkStateConnecting(), p.honey)
			}
		})

		// 2. 卡片回调长连接
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			bodyText(m.LarkBotVerifyCardStream(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
			if st.CardReady {
				rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
			} else {
				rolesSoftBadge(m.LarkStateConnecting(), p.honey)
			}
		})

		// 3. 本连接主人 Open ID（未识别时可在向导内一键 OAuth 识别，避免发测试卡受阻）
		if connOwner != "" {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				mutedText(m.LarkOwnerLabel(), style.NoShrink(true))
				ui.Spacer()
				smallText(connOwner, style.Palette.Text, style.Font(monoFont), style.SingleLine(true))
			})
		} else {
			rolesAlertBox(p.honey, m.LarkBotSetupOwnerMissing())
			if s.authErr != "" {
				smallText(s.authErr, style.Palette.Danger)
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if s.authState == larkSetupAuthWaiting && s.authURL != "" {
					url := s.authURL
					pressable(accentButton(m.LarkSetupOpenBrowser())).OnClick(func() {
						c.OpenURL(url)
					})
					pressable(textButton(m.LarkSetupAuthCancel())).OnClick(func() {
						a.cancelLarkSetupAuth()
						a.markLarkSetupDirty()
					})
				} else {
					busy := s.authState == larkSetupAuthStarting
					pressable(compactButton(m.LarkBotSetupAuthOwnerBtn())).Key("lark-bot-setup-auth-owner").Disabled(busy).OnClick(func() {
						a.startLarkSetupAuth(c, true)
					})
				}
			})
		}

		// 4. 交互测试卡回调闭环
		hline()
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			bodyText(m.LarkBotVerifyCardTest(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
			if st.TestCardVerified {
				rolesSoftBadge(m.LarkBotTestCardVerified(), p.sage)
			} else {
				sending := s.testCardSending == s.botSavedID
				lbl := m.LarkBotSendTestCard()
				if sending {
					lbl = m.LarkBotSendingTestCard()
				}
				canSend := s.botSavedID != "" && st.MsgReady && st.CardReady && connOwner != "" && !sending
				pressable(accentButton(lbl)).Key("lark-bot-setup-test-card").Disabled(!canSend).OnClick(func() {
					a.sendLarkBotTestCard(s.botSavedID)
				})
			}
		})
		if st.TestCardSentAt > 0 && !st.TestCardVerified {
			smallText(m.LarkBotTestCardSent(), p.sky)
		}
		if s.testCardErr != "" {
			smallText(s.testCardErr, style.Palette.Danger)
		}
	})
}
