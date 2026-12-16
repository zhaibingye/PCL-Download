// Package bridge 在一条可靠、有序的 DataChannel 和本地游戏 TCP 连接之间双向转发。
package bridge

import (
	"context"
	"errors"
	"io"
	"time"
)

const (
	// 每次向已分离的 Pion 通道写入一条二进制消息；对端必须一次收下它。
	frameSize = 16 << 10
	// Pion 默认允许异步排队。只限制单个玩家，不能让慢玩家拖住整个房间。
	sendLimit = 256 << 10
)

// Pion 分离后返回的 *datachannel.DataChannel 实现了此接口。
// 纯同步的 io.ReadWriteCloser（如 net.Pipe）则由 Write 自身施加背压。
type buffered interface {
	BufferedAmount() uint64
}

// Run 接管两个连接。任一方向结束或上下文取消时，同时退出两个方向。
// 不支持 TCP 半关闭；正常 EOF 返回 nil。连接必须允许并发读写及关闭。
func Run(ctx context.Context, tcp, channel io.ReadWriteCloser) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- pump(ctx, channel, tcp) }()
	go func() { results <- pump(ctx, tcp, channel) }()

	var err error
	remaining := 2
	select {
	case err = <-results:
		remaining--
	case <-ctx.Done():
		err = ctx.Err()
	}

	cancel()
	_ = tcp.Close()
	// SCTP Stream.Close 只关闭写方向，不能等远端发回重置才让本地读协程退出。
	now := time.Now()
	if c, ok := channel.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = c.SetReadDeadline(now)
	}
	if c, ok := channel.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = c.SetWriteDeadline(now)
	}
	_ = channel.Close()
	for ; remaining > 0; remaining-- {
		<-results
	}
	return err
}

func pump(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, frameSize)
	queue, _ := dst.(buffered)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := src.Read(buf)
		if errors.Is(err, io.ErrShortBuffer) {
			// 消息过大时不能交付截断的前缀，否则会破坏游戏协议。
			return err
		}
		if n > 0 {
			if queue != nil && queue.BufferedAmount() > sendLimit-uint64(n) {
				if e := waitBelow(ctx, queue, sendLimit/2, 30*time.Second); e != nil {
					return e
				}
			}
			written, e := dst.Write(buf[:n])
			if e != nil {
				return e
			}
			if written != n {
				return io.ErrShortWrite
			}
		}
		if errors.Is(err, io.EOF) {
			// 本地游戏已关闭时，给最后一条消息留出有限的确认时间。
			if queue != nil && queue.BufferedAmount() != 0 {
				return waitBelow(ctx, queue, 0, time.Second)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
}

// 仅在积压或关闭时轮询；正常传输不需要计时器或每帧创建协程。
func waitBelow(ctx context.Context, queue buffered, target uint64, limit time.Duration) error {
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for queue.BufferedAmount() > target {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return context.DeadlineExceeded
		case <-tick.C:
		}
	}
	return nil
}
