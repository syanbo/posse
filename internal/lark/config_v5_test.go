package lark

import (
	"errors"
	"os"
	"testing"
)

func TestSaveConfigRejectsNewerSchemaVersionOnDisk(t *testing.T) {
	home := t.TempDir()
	futureJSON := `{"schemaVersion":99,"revision":10,"ownerOpenId":"ou_owner","bots":[{"id":"b1","name":"Keke","profile":"p1","futureField":"keep-me"}]}`
	if err := os.WriteFile(ConfigPath(home), []byte(futureJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(home)
	if err != nil {
		t.Fatalf("LoadConfig future version: %v", err)
	}
	if !cfg.IsReadOnlyFutureVersion() {
		t.Fatal("expected IsReadOnlyFutureVersion=true for schemaVersion=99")
	}

	// 旧版尝试覆盖写盘必须返回 ErrNewerSchemaVersion，且原文件内容完好无损
	cfg.SchemaVersion = CurrentSchemaVersion
	err = SaveConfig(home, cfg)
	if !errors.Is(err, ErrNewerSchemaVersion) {
		t.Fatalf("SaveConfig over future schema = %v, want ErrNewerSchemaVersion", err)
	}
	after, err := os.ReadFile(ConfigPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != futureJSON {
		t.Fatalf("future config file was mutated: got %s", string(after))
	}
}

func TestCapPermissionAndOwnerBypassDefaults(t *testing.T) {
	cases := [][3]string{
		{PermSkip, PermReadOnly, PermReadOnly},
		{PermSkip, PermAsk, PermAsk},
		{PermAsk, PermReadOnly, PermReadOnly},
		{PermReadOnly, PermSkip, PermReadOnly},
		{PermAsk, "", PermAsk},
		{"", PermAsk, PermAsk},
	}
	for _, tc := range cases {
		if got := CapPermission(tc[0], tc[1]); got != tc[2] {
			t.Errorf("CapPermission(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}

	trueVal := true
	bot := NormalizeBot(BotConfig{
		ID:            "b1",
		Profile:       "p1",
		TriggerPolicy: TriggerSelf,
		GroupDefaults: &GroupDefaultsConfig{
			TriggerPolicy: TriggerSelf,
			MaxPermission: PermAsk,
			OwnerBypass:   true,
		},
		Chats: []ChatOverride{
			{ChatID: "oc_self", TriggerPolicy: TriggerSelf},
			{ChatID: "oc_open", TriggerPolicy: TriggerGroup},
			{ChatID: "oc_open_explicit", TriggerPolicy: TriggerGroup, OwnerBypass: &trueVal},
		},
	})
	if !bot.EffectiveOwnerBypassForChat("oc_self") {
		t.Fatal("self group should inherit groupDefaults.ownerBypass=true")
	}
	if bot.EffectiveOwnerBypassForChat("oc_open") {
		t.Fatal("open group must default ownerBypass=false to avoid confused deputy")
	}
	if !bot.EffectiveOwnerBypassForChat("oc_open_explicit") {
		t.Fatal("explicit ownerBypass=true on chat should take effect")
	}
	if got := bot.EffectiveMaxPermissionForChat("oc_open"); got != PermAsk {
		t.Fatalf("EffectiveMaxPermissionForChat(oc_open) = %q, want ask", got)
	}
}

func TestValidateEffectiveBotRejectsExternalDMAnyAndInvalidCaps(t *testing.T) {
	if err := ValidateEffectiveBot(BotConfig{
		ID:         "b1",
		Profile:    "p1",
		ExternalDM: &ExternalDMConfig{Policy: "any"},
	}); err == nil {
		t.Fatal("expected error for externalDm.policy=any")
	}
	if err := ValidateEffectiveBot(BotConfig{
		ID:         "b1",
		Profile:    "p1",
		ExternalDM: &ExternalDMConfig{Policy: ExternalDMAllowlist, MaxPermission: PermSkip},
	}); err == nil {
		t.Fatal("expected error for externalDm.maxPermission=skip")
	}
	if err := ValidateEffectiveBot(BotConfig{
		ID:      "b1",
		Profile: "p1",
		Chats:   []ChatOverride{{ChatID: "oc_1", MaxPermission: "root"}},
	}); err == nil {
		t.Fatal("expected error for invalid chat maxPermission")
	}
	if err := ValidateEffectiveBot(BotConfig{
		ID:         "b1",
		Profile:    "p1",
		ExternalDM: &ExternalDMConfig{Policy: ExternalDMAllowlist, MinSandbox: SandboxHost},
	}); err == nil {
		t.Fatal("expected error for externalDm.minSandbox=host")
	}
	if err := ValidateEffectiveBot(BotConfig{
		ID:      "b1",
		Profile: "p1",
		Chats:   []ChatOverride{{ChatID: "oc_1", MinSandbox: "container"}},
	}); err == nil {
		t.Fatal("expected error for invalid chat minSandbox")
	}

	bot := NormalizeBot(BotConfig{
		ID:      "b2",
		Profile: "p2",
		GroupDefaults: &GroupDefaultsConfig{
			TriggerPolicy: TriggerSelf,
			MinSandbox:    SandboxWorkspace,
		},
		Chats: []ChatOverride{
			{ChatID: "oc_inherit"},
			{ChatID: "oc_ro", MinSandbox: SandboxReadOnly},
		},
	})
	if eff, _ := bot.EffectiveForChat("oc_inherit"); eff.EffectiveMinSandbox != SandboxWorkspace {
		t.Fatalf("oc_inherit EffectiveMinSandbox = %q, want workspace", eff.EffectiveMinSandbox)
	}
	if eff, _ := bot.EffectiveForChat("oc_ro"); eff.EffectiveMinSandbox != SandboxReadOnly {
		t.Fatalf("oc_ro EffectiveMinSandbox = %q, want readonly", eff.EffectiveMinSandbox)
	}
}

func TestNormalizeUserChatPermissionAndMinSandbox(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID:           "lbot_user",
		Profile:      "cli_user",
		IdentityMode: IdentityUser,
		Chats: []ChatOverride{
			{ChatID: "oc_ro", PermissionMode: PermReadOnly, MinSandbox: SandboxWorkspace},
			{ChatID: "oc_skip", PermissionMode: PermSkip, MinSandbox: SandboxWorkspace},
			{ChatID: "oc_bound", TargetBotID: "bot_1", PermissionMode: PermSkip, MinSandbox: SandboxReadOnly},
		},
	})
	if eff, _ := bot.EffectiveForChat("oc_ro"); eff.PermissionMode != PermReadOnly || eff.EffectiveMinSandbox != SandboxWorkspace {
		t.Fatalf("oc_ro = (perm=%q sbx=%q), want (readonly, workspace)", eff.PermissionMode, eff.EffectiveMinSandbox)
	}
	if eff, _ := bot.EffectiveForChat("oc_skip"); eff.PermissionMode != PermSkip || eff.EffectiveMinSandbox != SandboxWorkspace {
		t.Fatalf("oc_skip = (perm=%q sbx=%q), want (skip, workspace)", eff.PermissionMode, eff.EffectiveMinSandbox)
	}
	ovBound, ok := bot.ChatOverrideOf("oc_bound")
	if !ok || ovBound.PermissionMode != "" || ovBound.MinSandbox != SandboxReadOnly {
		t.Fatalf("oc_bound override = %+v, want cleared PermissionMode and preserved MinSandbox=readonly", ovBound)
	}
}
