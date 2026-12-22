package main

import (
	"errors"
	"fmt"
	"strings"
)

type launchCLIOptions struct {
	UDID     string
	BundleID string
	Args     []string
	Env      map[string]string
	Restart  bool
}

func parseLaunchEnvPair(raw string) (string, string, error) {
	k, v, ok := strings.Cut(raw, "=")
	if !ok || strings.TrimSpace(k) == "" {
		return "", "", fmt.Errorf("invalid --env %q: expected KEY=VALUE", raw)
	}
	if strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) {
		return "", "", fmt.Errorf("invalid --env %q: contains NUL byte", raw)
	}
	return k, v, nil
}

// parseLaunchArgs 解析 `posse ios launch` 参数：
//   - 支持 `-u/--udid`、`--restart`（及 `--terminate-running-process`/`--terminate-existing`）、可重复 `-e/--env K=V`；
//   - 遇到 `--` 后全部参数原样透传给目标 App；
//   - 兼容历史位置参数 `launch [udid] <bundleId> [appArgs...]`（bundleId 之后的未知 flag 自动透传给 App）。
func parseLaunchArgs(args []string) (launchCLIOptions, error) {
	var opts launchCLIOptions
	var pos []string
	var appArgs []string
	passthrough := false

	addEnv := func(raw string) error {
		k, v, err := parseLaunchEnvPair(raw)
		if err != nil {
			return err
		}
		if opts.Env == nil {
			opts.Env = map[string]string{}
		}
		opts.Env[k] = v
		return nil
	}

	haveBundle := func() bool {
		if opts.UDID != "" {
			return len(pos) >= 1
		}
		if len(pos) >= 2 {
			return true
		}
		return len(pos) == 1 && !looksLikeUDID(pos[0])
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if passthrough {
			appArgs = append(appArgs, tok)
			continue
		}
		switch {
		case tok == "--":
			passthrough = true
		case tok == "-u" || tok == "--udid":
			if i+1 >= len(args) {
				return opts, errors.New("--udid requires a value")
			}
			i++
			opts.UDID = args[i]
		case strings.HasPrefix(tok, "--udid="):
			opts.UDID = strings.TrimPrefix(tok, "--udid=")
		case tok == "-e" || tok == "--env":
			if i+1 >= len(args) {
				return opts, errors.New("--env requires KEY=VALUE")
			}
			i++
			if err := addEnv(args[i]); err != nil {
				return opts, err
			}
		case strings.HasPrefix(tok, "--env="):
			if err := addEnv(strings.TrimPrefix(tok, "--env=")); err != nil {
				return opts, err
			}
		case strings.HasPrefix(tok, "-e="):
			if err := addEnv(strings.TrimPrefix(tok, "-e=")); err != nil {
				return opts, err
			}
		case tok == "--restart" || tok == "--terminate-running-process" || tok == "--terminate-existing":
			opts.Restart = true
		default:
			if haveBundle() {
				appArgs = append(appArgs, tok)
			} else if strings.HasPrefix(tok, "-") {
				return opts, fmt.Errorf("unknown launch flag %q (use -- before app arguments)", tok)
			} else {
				pos = append(pos, tok)
			}
		}
	}

	if opts.UDID == "" && len(pos) >= 2 && looksLikeUDID(pos[0]) {
		opts.UDID = pos[0]
		pos = pos[1:]
	}
	if len(pos) >= 1 {
		opts.BundleID = pos[0]
		if len(pos) > 1 {
			appArgs = append(pos[1:], appArgs...)
		}
	}
	opts.Args = appArgs
	return opts, nil
}
