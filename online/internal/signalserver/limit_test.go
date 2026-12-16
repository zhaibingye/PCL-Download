package signalserver

import (
	"testing"
	"time"
)

func TestAdmissionWindow(t *testing.T) {
	var w window
	now := time.Unix(100, 0)
	if !w.allow(now, time.Second, 2) || !w.allow(now, time.Second, 2) {
		t.Fatal("拒绝了额度内的请求")
	}
	if w.allow(now.Add(time.Second-time.Nanosecond), time.Second, 2) {
		t.Fatal("未限制超额请求")
	}
	if !w.allow(now.Add(time.Second), time.Second, 2) {
		t.Fatal("窗口结束后仍然拒绝请求")
	}
}
