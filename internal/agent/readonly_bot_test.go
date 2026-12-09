package agent

import "testing"

func TestReadOnlyPosseRoleCommands(t *testing.T) {
	allowed := []string{
		`posse role list`,
		`posse --json role list`,
		`posse role show Frontend`,
		`posse role learn-guide`,
		`posse role memory --self`,
		`posse role memory Frontend`,
		`posse role soul --self`,
		`posse role soul Frontend`,
		`posse role memory --self --append "check lock ordering"`,
		`posse role memory --self --append="check lock ordering"`,
		`posse role memory --append "check lock ordering" --self`,
		`posse role memory --append="check lock ordering" --self`,
		`posse bot list`,
		`posse --json bot list`,
		`posse bot show Frontend`,
		`posse bot learn-guide`,
		`posse bot memory --self`,
		`posse bot memory --self --append "check lock ordering"`,
		`posse bot soul --self`,
	}
	for _, cmd := range allowed {
		if !IsSafeReadOnlyCommandLineWithRoots(cmd, ScratchRoots{}) {
			t.Errorf("expected allowed in readonly: %s", cmd)
		}
	}

	blocked := []string{
		`posse role memory --self --append "x" -- OtherRole`,
		`posse role memory --self --set "x"`,
		`posse role memory --self --set ""`,
		`posse role memory --self -set "x"`,
		`posse role memory --self --clear`,
		`posse role memory --self -clear`,
		`posse role memory --self=false --append "x"`,
		`posse role memory --self --append "   "`,
		`posse role memory OtherRole --append "x"`,
		`posse role soul --self --set "new persona"`,
		`posse role soul --self --clear`,
		`posse role soul OtherRole --set "new persona"`,
		`posse role edit Frontend --permission skip`,
		`posse role rm Frontend`,
		`posse role add --name Evil --permission skip`,
		`posse role show -- OtherRole`,
		`posse bot add --name Evil --permission skip`,
		`posse bot rm Frontend`,
		`posse bot chat Frontend`,
		`posse bot chat reset Frontend`,
	}
	for _, cmd := range blocked {
		if IsSafeReadOnlyCommandLineWithRoots(cmd, ScratchRoots{}) {
			t.Errorf("expected blocked in readonly: %s", cmd)
		}
	}
}
