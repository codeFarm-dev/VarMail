// Package version 集中管理各组件版本号。
// 更新某组件后递增对应常量，并重新构建关联两端：
// 客户端上报自身版本，服务端以常量为「最新版本」比对并提示页面。
package version

// Notifier 是 Windows 托盘提醒客户端的版本号，每次发布新客户端时递增。
const Notifier = 7
