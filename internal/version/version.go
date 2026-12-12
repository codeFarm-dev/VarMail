// Package version 集中管理各组件版本号。
// 服务端与客户端各自独立计数，互不影响。
//
// 版本号规则（四段式 a.b.c.d）：
//   - 前三位（a、b、c）：均不自动修改、也不自动进位，仅在用户明确要求升级时才修改；
//   - 第四位（d）：唯一自动递增的位，从 0 开始、无最大数值限制；每完成一个功能修改或问题修复即 +1
//     （不向第三位进位，如 1.0.0.9 → 1.0.0.10，1.0.0.99 → 1.0.0.100）。
//
// 更新某组件后递增对应常量，并重新构建关联两端：
// 客户端上报自身版本，服务端以常量为「最新版本」比对并提示页面。
package version

import (
	"fmt"
	"strconv"
	"strings"
)

// Server 是服务端（含网页端）版本号。
const Server = "1.0.0.3"

// Notifier 是 Windows 托盘提醒客户端版本号。
const Notifier = "1.0.0.0"

// Next 按四段式版本号规则计算下一个版本号：
// 仅第四位 +1（无上限、不进位），前三位保持不变。
func Next(current string) (string, error) {
	parts := strings.Split(strings.TrimSpace(current), ".")
	if len(parts) != 4 {
		return "", fmt.Errorf("invalid 4-segment version %q", current)
	}
	var nums [4]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return "", fmt.Errorf("invalid version segment %q in %q", p, current)
		}
		nums[i] = n
	}
	nums[3]++
	return fmt.Sprintf("%d.%d.%d.%d", nums[0], nums[1], nums[2], nums[3]), nil
}
