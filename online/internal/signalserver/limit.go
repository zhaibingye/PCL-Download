package signalserver

import "time"

// 固定窗口；只由持有服务端锁的协程或连接自己的读取协程访问。
// 不依据客户端可伪造的转发头分配桶，反代可在外层按真实来源另行限速。
type window struct {
	until time.Time
	count int
}

func (w *window) allow(now time.Time, period time.Duration, limit int) bool {
	if !now.Before(w.until) {
		w.until, w.count = now.Add(period), 0
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}
