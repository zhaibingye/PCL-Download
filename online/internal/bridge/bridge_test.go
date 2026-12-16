package bridge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

type testChannel struct {
	net.Conn
	queued  atomic.Uint64
	checked chan struct{}
}

func (c *testChannel) BufferedAmount() uint64 {
	select {
	case c.checked <- struct{}{}:
	default:
	}
	return c.queued.Load()
}

func (c *testChannel) Write(p []byte) (int, error) {
	if len(p) == 0 || len(p) > frameSize {
		return 0, io.ErrShortBuffer
	}
	return c.Conn.Write(p)
}

func startBridge(t *testing.T) (game, remote net.Conn, ch *testChannel, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	game, tcp := net.Pipe()
	remote, wire := net.Pipe()
	ch = &testChannel{Conn: wire, checked: make(chan struct{}, 1)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(func() {
		cancel()
		_ = game.Close()
		_ = remote.Close()
	})
	result := make(chan error, 1)
	go func() { result <- Run(ctx, tcp, ch) }()
	return game, remote, ch, cancel, result
}

func checkResult(t *testing.T, done <-chan error, want error) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("Run = %v, want %v", err, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("转发协程未随连接退出")
	}
}

func transfer(t *testing.T, dst, src net.Conn, p []byte) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := src.Write(p)
		written <- err
	}()
	out := make([]byte, len(p))
	if _, err := io.ReadFull(dst, out); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, p) {
		t.Fatal("转发后字节不匹配")
	}
}

func TestRoundTripAndEOF(t *testing.T) {
	game, remote, _, _, done := startBridge(t)
	transfer(t, remote, game, bytes.Repeat([]byte{0, 255, 77}, frameSize*9+3))
	transfer(t, game, remote, bytes.Repeat([]byte{0, 1, 2, 3}, frameSize/4))
	_ = remote.Close()
	checkResult(t, done, nil)
	if _, err := game.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("本地连接未关闭：%v", err)
	}
}

func TestBackpressure(t *testing.T) {
	game, remote, ch, _, done := startBridge(t)
	ch.queued.Store(sendLimit)
	if _, err := game.Write([]byte{42}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch.checked:
	case <-time.After(time.Second):
		t.Fatal("未检查发送队列")
	}
	_ = remote.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	buf := make([]byte, 1)
	if _, err := remote.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("队列满时仍然发送：%v", err)
	}
	_ = remote.SetReadDeadline(time.Time{})
	ch.queued.Store(0)
	if _, err := io.ReadFull(remote, buf); err != nil || buf[0] != 42 {
		t.Fatalf("解除背压后未继续发送：%x, %v", buf, err)
	}
	_ = game.Close()
	checkResult(t, done, nil)
}

func TestCancellation(t *testing.T) {
	for _, mode := range []string{"idle", "queued", "blocked-write"} {
		t.Run(mode, func(t *testing.T) {
			game, _, ch, cancel, done := startBridge(t)
			if mode == "queued" {
				ch.queued.Store(sendLimit)
			}
			if mode != "idle" {
				if _, err := game.Write([]byte{42}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-ch.checked:
				case <-time.After(time.Second):
					t.Fatal("未进入发送阶段")
				}
			}
			cancel()
			checkResult(t, done, context.Canceled)
		})
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestShortWriteIsFatal(t *testing.T) {
	err := pump(context.Background(), shortWriter{}, bytes.NewReader([]byte("abc")))
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("短写未报错：%v", err)
	}
}

type finalRead struct{ err error }

func (r finalRead) Read(p []byte) (int, error) { return copy(p, "abc"), r.err }

func TestFinalRead(t *testing.T) {
	var dst bytes.Buffer
	if err := pump(context.Background(), &dst, finalRead{io.EOF}); err != nil || dst.String() != "abc" {
		t.Fatalf("带 EOF 的最后一段数据未正常交付：%q, %v", dst.String(), err)
	}
	dst.Reset()
	if err := pump(context.Background(), &dst, finalRead{io.ErrShortBuffer}); !errors.Is(err, io.ErrShortBuffer) || dst.Len() != 0 {
		t.Fatalf("超长消息不应交付前缀：%q, %v", dst.String(), err)
	}
}

// 模拟 Pion：Close 只关闭写端，已阻塞的 Read 必须靠读截止时间唤醒。
type sendCloseOnly struct{ net.Conn }

func (sendCloseOnly) Close() error { return nil }

func TestLocalEOFWakesDetachedRead(t *testing.T) {
	game, tcp := net.Pipe()
	remote, ch := net.Pipe()
	defer remote.Close()
	defer ch.Close()
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), tcp, sendCloseOnly{ch}) }()
	transfer(t, game, remote, []byte("abc"))
	_ = game.Close()
	checkResult(t, done, nil)
}
