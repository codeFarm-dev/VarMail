package api

import (
	"testing"
	"time"
)

func TestInQuietHours(t *testing.T) {
	at := func(hh, mm int) time.Time {
		return time.Date(2026, 10, 17, hh, mm, 0, 0, time.Local)
	}
	// 同日时段 09:00-18:00
	if !inQuietHours("09:00", "18:00", at(10, 0)) {
		t.Error("10:00 应处于 09:00-18:00 免打扰")
	}
	if inQuietHours("09:00", "18:00", at(20, 0)) {
		t.Error("20:00 不应处于 09:00-18:00 免打扰")
	}
	// 边界：开始时刻算入，结束时刻算退出
	if !inQuietHours("09:00", "18:00", at(9, 0)) {
		t.Error("09:00 整点应算入免打扰")
	}
	if inQuietHours("09:00", "18:00", at(18, 0)) {
		t.Error("18:00 整点应退出免打扰")
	}
	// 跨夜 22:00-08:00
	if !inQuietHours("22:00", "08:00", at(23, 30)) {
		t.Error("23:30 应处于跨夜免打扰")
	}
	if !inQuietHours("22:00", "08:00", at(7, 0)) {
		t.Error("07:00 应处于跨夜免打扰")
	}
	if inQuietHours("22:00", "08:00", at(12, 0)) {
		t.Error("12:00 不应处于跨夜免打扰")
	}
	// 未配置/非法：永不免打扰
	if inQuietHours("", "", at(3, 0)) {
		t.Error("空时段不应免打扰")
	}
	if inQuietHours("22:00", "", at(3, 0)) {
		t.Error("只填一个时间不应免打扰")
	}
	if inQuietHours("22:00", "22:00", at(23, 0)) {
		t.Error("起止相等不应免打扰")
	}
}
