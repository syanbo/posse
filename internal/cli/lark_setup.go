package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"posse/internal/lark"
	"posse/internal/rpc"
)

func cmdLarkDoctor(e *env, args []string) error {
	fs := flag.NewFlagSet("lark doctor", flag.ContinueOnError)
	profile := fs.String("profile", "", "check a specific lark-cli profile")
	stylePath := fs.String("style-path", "", "custom chat-style.md path")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse lark doctor [--profile P] [--style-path FILE]")
	}
	var out lark.SetupDoctorResult
	if err := e.call("lark.setup.doctor", map[string]any{
		"profile":   strings.TrimSpace(*profile),
		"stylePath": strings.TrimSpace(*stylePath),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if out.NodeReady {
			fmt.Fprintf(e.out, "node:      ok (%s %s)\n", out.NodeVersion, out.NodePath)
		} else {
			fmt.Fprintln(e.out, "node:      missing (optional; standalone lark-cli binary is also available)")
		}
		if out.LarkCLIReady {
			fmt.Fprintf(e.out, "lark-cli:  ok (%s %s)\n", out.LarkCLIVersion, out.LarkCLIPath)
		} else {
			fmt.Fprintln(e.out, "lark-cli:  missing (install via `npm install -g @larksuite/cli` or GitHub Releases)")
		}
		if out.ProfilesErr != "" {
			fmt.Fprintf(e.out, "profiles:  error: %s\n", out.ProfilesErr)
		} else if len(out.Profiles) == 0 {
			fmt.Fprintln(e.out, "profiles:  (none; run `posse lark setup` to import a team profile)")
		} else {
			fmt.Fprintln(e.out, "profiles:")
			for _, p := range out.Profiles {
				mark := " "
				if p.Active {
					mark = "*"
				}
				scopeState := "unchecked"
				switch {
				case p.ScopeCheckErr != "":
					scopeState = "check_err=" + p.ScopeCheckErr
				case p.UserScopesOK:
					scopeState = fmt.Sprintf("user_scopes=ok(%d)", len(p.GrantedScopes))
				case len(p.MissingScopes) > 0:
					scopeState = fmt.Sprintf("missing=%s", strings.Join(p.MissingScopes, ","))
				}
				line := fmt.Sprintf("  %s %-20s app=%s user=%s", mark, p.Name, p.AppID, p.User)
				if p.OwnerOpenID != "" {
					line += " owner=" + p.OwnerOpenID
				}
				line += " " + scopeState
				fmt.Fprintln(e.out, line)
			}
		}
		if out.StyleStatus.StopSlopReady {
			fmt.Fprintf(e.out, "stop-slop: ok (%s %s)\n", out.StyleStatus.StopSlopVersion, out.StyleStatus.StopSlopBin)
		} else {
			fmt.Fprintln(e.out, "stop-slop: missing (install to ~/.local/bin/stop-slop)")
		}
		fmt.Fprintf(e.out, "style:     %s (exists=%v, rules=%d)\n", out.StyleStatus.StylePath, out.StyleStatus.StyleExists, out.StyleStatus.RuleCount)
	})
}

// cmdLarkSetup 引导导入纯 User 飞书应用 profile 并完成精准 --scope OAuth 授权。
// 出于安全边界刻意不提供 --app-secret 命令行参数，App Secret 仅通过无回显终端输入或 stdin 传入。
func cmdLarkSetup(e *env, args []string) error {
	fs := flag.NewFlagSet("lark setup", flag.ContinueOnError)
	profile := fs.String("profile", "", "named lark-cli profile (appends without replacing existing profiles)")
	appID := fs.String("app-id", "", "Feishu App ID (cli_xxx)")
	brand := fs.String("brand", "feishu", "brand (feishu|lark)")
	snippetPath := fs.String("snippet", "", "path to team profile JSON snippet (no secret), or '-' for stdin")
	rotate := fs.Bool("rotate", false, "rotate App Secret on an existing named profile")
	strictUser := fs.Bool("strict-user", false, "enable single-profile strict-mode user (never global)")
	noAuth := fs.Bool("no-auth", false, "import profile only and skip OAuth authorization")
	noQR := fs.Bool("no-qr", false, "do not render ASCII QR code in terminal")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse lark setup [--profile P] [--app-id ID] [--brand feishu|lark] [--snippet FILE|-] [--rotate] [--strict-user] [--no-auth] [--no-qr]")
	}

	profName := strings.TrimSpace(*profile)
	aid := strings.TrimSpace(*appID)
	br := strings.TrimSpace(*brand)
	usedStdinForSnippet := false

	if sp := strings.TrimSpace(*snippetPath); sp != "" {
		var raw []byte
		if sp == "-" {
			usedStdinForSnippet = true
			raw, err = io.ReadAll(io.LimitReader(os.Stdin, 64*1024))
		} else {
			raw, err = os.ReadFile(sp)
		}
		if err != nil {
			return fmt.Errorf("lark setup: read snippet: %w", err)
		}
		snip, serr := lark.ParseTeamProfileSnippet(string(raw))
		if serr != nil {
			return fmt.Errorf("lark setup: %w", serr)
		}
		if profName == "" {
			profName = snip.ProfileName
		}
		if aid == "" {
			aid = snip.AppID
		}
		if br == "" || br == "feishu" {
			br = snip.Brand
		}
	}

	if aid == "" {
		return errors.New("lark setup: --app-id or --snippet is required")
	}
	if profName == "" {
		profName = aid
	}
	if err := lark.ValidateAppID(aid); err != nil {
		return fmt.Errorf("lark setup: %w", err)
	}
	if err := lark.ValidateProfileName(profName); err != nil {
		return fmt.Errorf("lark setup: %w", err)
	}

	// 检查该 AppID 是否已有现成 profile（非轮换模式可免输 Secret 直接复用）
	needSecret := *rotate
	if !needSecret {
		var doc lark.SetupDoctorResult
		if derr := e.call("lark.setup.doctor", map[string]any{"profile": profName}, &doc); derr == nil {
			reusable := false
			for _, p := range doc.Profiles {
				if strings.TrimSpace(p.AppID) == aid {
					reusable = true
					break
				}
			}
			needSecret = !reusable
		} else {
			needSecret = true
		}
	}

	var secret string
	if needSecret {
		secret, err = readSecretNoEcho(e.errOut, usedStdinForSnippet)
		if err != nil {
			return fmt.Errorf("lark setup: %w", err)
		}
		if strings.TrimSpace(secret) == "" {
			return errors.New("lark setup: app secret is required")
		}
	}

	mode := "add"
	if *rotate {
		mode = "rotate"
	}
	var importOut lark.ImportProfileResult
	err = e.call("lark.setup.importProfile", lark.ImportProfileParams{
		ProfileName:       profName,
		AppID:             aid,
		AppSecret:         secret,
		Brand:             br,
		Mode:              mode,
		StrictProfileUser: *strictUser,
	}, &importOut)
	secret = ""
	if err != nil {
		return err
	}

	if *noAuth {
		return e.emit(importOut, func() {
			switch {
			case importOut.Reused:
				fmt.Fprintf(e.out, "reused existing profile %s (app=%s)\n", importOut.ProfileName, importOut.AppID)
			case importOut.Rotated:
				fmt.Fprintf(e.out, "rotated App Secret for profile %s (app=%s)\n", importOut.ProfileName, importOut.AppID)
			default:
				fmt.Fprintf(e.out, "added profile %s (app=%s)\n", importOut.ProfileName, importOut.AppID)
			}
			if importOut.StrictApplied {
				fmt.Fprintf(e.out, "enabled single-profile strict-mode user on %s\n", importOut.ProfileName)
			}
		})
	}

	if err := e.ensureDaemon(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var startRes lark.AuthStartResult
	conn, brStream, err := rpc.Open(ctx, e.socket, "lark.setup.auth", map[string]any{
		"profile": importOut.ProfileName,
	}, &startRes)
	if err != nil {
		return err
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

	if !e.json {
		fmt.Fprintf(e.out, "Profile ready: %s (app=%s)\n", importOut.ProfileName, importOut.AppID)
		fmt.Fprintf(e.out, "Open in browser: %s\n", startRes.VerificationURL)
		if startRes.UserCode != "" {
			fmt.Fprintf(e.out, "User code: %s\n", startRes.UserCode)
		}
		fmt.Fprintln(e.out, "Security note: only authorize links or QR codes generated by this Posse session.")
		if len(startRes.MissingAppScopes) > 0 {
			fmt.Fprintf(e.errOut, "Warning: app is missing user scopes: %s\n", strings.Join(startRes.MissingAppScopes, ", "))
		}
		if !*noQR && startRes.VerificationURL != "" {
			fmt.Fprintln(e.out)
			_ = printQR(e.out, startRes.VerificationURL)
			fmt.Fprintln(e.out)
		}
		fmt.Fprintln(e.out, "Waiting for authorization...")
	}

	type authFrame struct {
		Kind   string                   `json:"kind"`
		Result *lark.AuthCompleteResult `json:"result,omitempty"`
		Error  string                   `json:"error,omitempty"`
	}
	var finalResult *lark.AuthCompleteResult
	for {
		line, rerr := brStream.ReadBytes('\n')
		if len(line) > 0 {
			var frame authFrame
			if json.Unmarshal(line, &frame) == nil {
				switch frame.Kind {
				case "waiting":
					continue
				case "done":
					finalResult = frame.Result
				case "expired":
					return fmt.Errorf("lark setup: authorization expired (%s); re-run `posse lark setup`", frame.Error)
				case "error":
					return fmt.Errorf("lark setup: authorization failed: %s", frame.Error)
				}
				if finalResult != nil {
					break
				}
			}
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return errors.New("lark setup: cancelled")
			}
			if rerr == io.EOF && finalResult != nil {
				break
			}
			return fmt.Errorf("lark setup: auth stream ended: %w", rerr)
		}
	}

	summary := map[string]any{
		"import": importOut,
		"start":  startRes,
		"auth":   finalResult,
	}
	if err := e.emit(summary, func() {
		fmt.Fprintf(e.out, "Authorized profile %s\n", importOut.ProfileName)
		if finalResult != nil {
			if finalResult.OwnerOpenID != "" {
				fmt.Fprintf(e.out, "Owner Open ID: %s\n", finalResult.OwnerOpenID)
			}
			switch {
			case finalResult.ScopeCheckErr != "":
				fmt.Fprintf(e.errOut, "Scope verification failed: %s\n", finalResult.ScopeCheckErr)
			case len(finalResult.MissingScopes) > 0:
				fmt.Fprintf(e.errOut, "Missing required user scopes: %s\n", strings.Join(finalResult.MissingScopes, ", "))
			default:
				fmt.Fprintf(e.out, "User scopes verified (%d granted, refresh_token=%v)\n", len(finalResult.GrantedScopes), finalResult.RefreshTokenIssued)
				if !finalResult.RefreshTokenIssued {
					fmt.Fprintln(e.errOut, "Warning: refresh_token was not issued; ask the app admin to enable user_access_token refresh in Feishu console.")
				}
			}
		}
		if finalResult != nil && finalResult.ScopeCheckErr == "" && len(finalResult.MissingScopes) == 0 {
			fmt.Fprintf(e.out, "Next: posse lark add --profile %s --identity user --name %s\n", importOut.ProfileName, importOut.ProfileName)
		}
	}); err != nil {
		return err
	}
	if finalResult != nil {
		if finalResult.ScopeCheckErr != "" {
			return fmt.Errorf("lark setup: scope verification failed: %s", finalResult.ScopeCheckErr)
		}
		if len(finalResult.MissingScopes) > 0 {
			return fmt.Errorf("lark setup: missing required user scopes: %s", strings.Join(finalResult.MissingScopes, ", "))
		}
	}
	return nil
}

func cmdLarkTestCard(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark test-card", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: posse lark test-card <app>")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark test-card: bot %q not found", pos[0])
	}
	var out struct {
		Sent      bool   `json:"sent"`
		MessageID string `json:"messageId"`
	}
	if err := e.call("lark.bots.testCard", map[string]any{"botId": bot.ID}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "sent verification test card for %s (messageId=%s); click the button in Feishu to confirm callback delivery\n", bot.Name, out.MessageID)
	})
}

func cmdLarkStyleInit(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark style init", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse lark style init")
	}
	var out struct {
		Path    string           `json:"path"`
		Created bool             `json:"created"`
		Status  lark.StyleStatus `json:"status"`
	}
	if err := e.call("lark.style.initSkeleton", map[string]any{}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if out.Created {
			fmt.Fprintf(e.out, "created empty chat style skeleton: %s\n", out.Path)
		} else {
			fmt.Fprintf(e.out, "chat style file already exists: %s (rules=%d)\n", out.Path, out.Status.RuleCount)
		}
	})
}

func cmdLarkStyleInstallChecker(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("lark style install-checker", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse lark style install-checker")
	}
	var out lark.InstallStopSlopResult
	if err := e.call("lark.style.installStopSlop", map[string]any{}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "installed %s (%s) -> %s\n", out.Version, out.Tag, out.BinaryPath)
		fmt.Fprintf(e.out, "verified sha256: %s\n", out.SHA256)
	})
}

func cmdLarkStyleSample(e *env, args []string) error {
	fs := flag.NewFlagSet("lark style sample", flag.ContinueOnError)
	var chatIDs multiFlag
	fs.Var(&chatIDs, "chat", "specific bound chatId to sample (repeatable)")
	limit := fs.Int("limit", 12, "maximum number of human reply samples (1-20)")
	asPrompt := fs.Bool("prompt", false, "output a ready-to-paste stop-slop-zh learning prompt after reviewing samples")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: posse lark style sample <app> [--chat ID]... [--limit N] [--prompt]")
	}
	listed, err := loadLarkBots(e)
	if err != nil {
		return err
	}
	bot, ok := findLarkBot(listed.Bots, pos[0])
	if !ok {
		return fmt.Errorf("lark style sample: bot %q not found", pos[0])
	}
	var out lark.StyleSampleResult
	if err := e.call("lark.style.sample", lark.StyleSampleParams{
		BotID:   bot.ID,
		ChatIDs: []string(chatIDs),
		Limit:   *limit,
	}, &out); err != nil {
		return err
	}
	if *asPrompt {
		prompt := lark.BuildStyleLearningPrompt(out.StylePath, out.Samples)
		return e.emit(map[string]any{"sample": out, "prompt": prompt}, func() {
			fmt.Fprintln(e.out, prompt)
		})
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "sampled %d human replies from %d chat(s) (excluded %d AI/proxy replies)\n", len(out.Samples), out.ScannedChats, out.ExcludedProxyCount)
		fmt.Fprintln(e.out, "Privacy note: review and remove any sensitive details before pasting samples to an AI agent.")
		for i, s := range out.Samples {
			fmt.Fprintf(e.out, "\n[%d] (%s)\n", i+1, s.Scene)
			if s.PeerText != "" {
				fmt.Fprintf(e.out, "  Peer: %s\n", s.PeerText)
			}
			fmt.Fprintf(e.out, "  Me:   %s\n", s.MyReply)
		}
		if len(out.Samples) > 0 {
			fmt.Fprintf(e.out, "\nRe-run with --prompt to generate a stop-slop-zh learning prompt for %s.\n", out.StylePath)
		}
	})
}

func readSecretNoEcho(promptOut io.Writer, stdinConsumed bool) (string, error) {
	if stdinConsumed {
		// 当 --snippet - 已占用了管道 stdin 时，尝试从 /dev/tty 无回显读取 App Secret。
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return "", errors.New("cannot read App Secret after reading snippet from stdin; pass --snippet <file> instead")
		}
		defer tty.Close()
		fmt.Fprint(tty, "App Secret: ")
		raw, rerr := term.ReadPassword(int(tty.Fd()))
		defer clear(raw)
		fmt.Fprintln(tty)
		if rerr != nil {
			return "", rerr
		}
		return strings.TrimSpace(string(raw)), nil
	}
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(promptOut, "App Secret: ")
		raw, err := term.ReadPassword(fd)
		defer clear(raw)
		fmt.Fprintln(promptOut)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(raw)), nil
	}
	br := bufio.NewReader(io.LimitReader(os.Stdin, 4096))
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
