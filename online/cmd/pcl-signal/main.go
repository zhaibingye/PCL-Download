package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/zhaibingye/PCL-Download/online/internal/signalserver"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:3010", "信令监听地址（生产环境请通过 WSS 反向代理）")
	flag.Parse()
	mux := http.NewServeMux()
	mux.Handle("/ws", signalserver.New())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal("无法监听信令端口：", err)
	}
	// Keep the dynamically assigned port discoverable for a local smoke test.
	log.SetOutput(os.Stderr)
	log.Printf("listening on %s", listener.Addr())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	if err := srv.Serve(listener); err != nil && !strings.Contains(err.Error(), "Server closed") {
		log.Fatal("信令服务退出：", err)
	}
}
