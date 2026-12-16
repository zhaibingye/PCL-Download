package signalserver

import (
	"context"
	"testing"
	"time"

	"github.com/zhaibingye/PCL-Download/online/internal/peer"
	"github.com/zhaibingye/PCL-Download/online/internal/proto"
)

func TestPionCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, err := peer.New("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := peer.New("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	offer, err := h.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := g.Answer(ctx, offer)
	if err != nil {
		t.Fatal(err)
	}
	for kind, data := range map[string]string{"offer": offer, "answer": answer} {
		if !validSignal(proto.Message{Type: kind, SDP: data, Peer: peerID}) {
			t.Errorf("服务端拒绝了本版 Pion 实际生成的 %s", kind)
		}
	}
}
