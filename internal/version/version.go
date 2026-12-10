// Package version 集中管理各组件版本号。
// 服务端与客户端各自独立计数，互不影响。
//
// 版本号规则（四段式 a.b.c.d）：
//   - 第一位（a）：当前固定为 1，除非用户明确要求，否则不主动修改；
//   - 第二位（b）：当前固定为 0，除非用户明确要求，否则不主动修改；
//   - 第三位（c）：从 0 开始，由第四位进位递增，无最大数值限制，可一直往上增加；
//   - 第四位（d）：从 0 开始，最大为 9；每完成一个功能的代码修改即 +1，
//     当第四位到 9 时再 +1 则第三位 +1、第四位归 0（如 1.0.0.9 → 1.0.1.0，1.0.9.9 → 1.0.10.0）。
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
const Server = "1.0.0.1"

// Notifier 是 Windows 托盘提醒客户端版本号。
const Notifier = "1.0.0.0"

// Next 按四段式版本号规则计算下一个版本号：
// 第四位 +1，若第四位为 9 则第三位 +1 且第四位归 0；第三位无上限，第一、二位保持不变。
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
	if nums[3] >= 9 {
		nums[2]++
		nums[3] = 0
	} else {
		nums[3]++
	}
	return fmt.Sprintf("%d.%d.%d.%d", nums[0], nums[1], nums[2], nums[3]), nil
}
