package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const applyUpdateArg = "--apply-update"

type applyUpdatePlan struct {
	Target     string
	WaitPID    int
	LaunchArgs []string
}

// parseApplyUpdateArgs 解析自动更新替换进程的命令行参数：
// main.exe --apply-update <targetExe> <waitPID> <base64url(json args)>。
func parseApplyUpdateArgs(args []string) (*applyUpdatePlan, bool, error) {
	if len(args) == 0 || args[0] != applyUpdateArg {
		return nil, false, nil
	}
	if len(args) != 4 {
		return nil, true, errors.New("参数数量不正确")
	}
	target := strings.TrimSpace(args[1])
	if target == "" {
		return nil, true, errors.New("缺少目标程序路径")
	}
	pid, err := strconv.Atoi(args[2])
	if err != nil || pid < 0 {
		return nil, true, errors.New("进程号无效")
	}
	raw, err := base64.RawURLEncoding.DecodeString(args[3])
	if err != nil {
		return nil, true, errors.New("启动参数编码无效")
	}
	var launchArgs []string
	if err := json.Unmarshal(raw, &launchArgs); err != nil {
		return nil, true, errors.New("启动参数内容无效")
	}
	return &applyUpdatePlan{Target: target, WaitPID: pid, LaunchArgs: launchArgs}, true, nil
}

func encodeApplyUpdateArgs(plan *applyUpdatePlan) ([]string, error) {
	launchArgs := plan.LaunchArgs
	if launchArgs == nil {
		launchArgs = []string{}
	}
	raw, err := json.Marshal(launchArgs)
	if err != nil {
		return nil, err
	}
	return []string{
		applyUpdateArg,
		plan.Target,
		strconv.Itoa(plan.WaitPID),
		base64.RawURLEncoding.EncodeToString(raw),
	}, nil
}

// filterApplyUpdateArgs 去掉内部更新参数，避免新版本把旧版的替换参数继续传下去。
func filterApplyUpdateArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == applyUpdateArg {
			break
		}
		out = append(out, a)
	}
	return out
}
