package poet

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/uot"
)

// anytls / naive carry UDP as UDP-over-TCP. Since sing 2026-12 uot.Conn
// writes its header in place, so the copy loop must reserve headroom it
// finds through N.CalculateFrontHeadroom(destination). The limiter wrapper
// sits on that path; if it hides the headroom, the first UDP reply panics
// the whole process (found in the 1.14.9 sync with the real binary).
func TestRoutedPacketConnectionKeepsUoTHeadroom(t *testing.T) {
	controllerService, cleanup := installRoutingTestController(t, "uot-in")
	defer cleanup()
	user := addRoutingTestUser(t, controllerService)

	serverSide, clientSide := net.Pipe()
	defer serverSide.Close()
	defer clientSide.Close()
	inner := uot.NewConn(serverSide, uot.Request{})
	wrapped := RoutedPacketConnection(context.Background(), inner, adapter.InboundContext{
		Inbound: "uot-in",
		User:    "one@example.com",
		Source:  M.ParseSocksaddr("192.0.2.21:4321"),
	})
	want := N.CalculateFrontHeadroom(inner)
	if want == 0 {
		t.Fatal("uot.Conn no longer asks for headroom; this test no longer covers anything")
	}
	if got := N.CalculateFrontHeadroom(wrapped); got != want {
		t.Fatalf("front headroom through the routed conn = %d, want %d", got, want)
	}

	payload := []byte("uot-download")
	source := M.ParseSocksaddr("198.51.100.3:53")
	received := make(chan error, 1)
	go func() {
		clientConn := uot.NewConn(clientSide, uot.Request{})
		buffer := buf.NewPacket()
		defer buffer.Release()
		destination, err := clientConn.ReadPacket(buffer)
		if err == nil && (!bytes.Equal(buffer.Bytes(), payload) || destination != source) {
			err = io.ErrUnexpectedEOF
		}
		received <- err
	}()
	if _, err := bufio.CopyPacket(wrapped, &oneShotPacketReader{data: payload, from: source}); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	select {
	case err := <-received:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client never received the UoT packet")
	}
	if _, recv := user.GetTraffic(); recv != int64(len(payload)) {
		t.Fatalf("download counter = %d, want %d", recv, len(payload))
	}
}

type oneShotPacketReader struct {
	data []byte
	from M.Socksaddr
	done bool
}

func (r *oneShotPacketReader) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	if r.done {
		return M.Socksaddr{}, io.EOF
	}
	r.done = true
	_, err := buffer.Write(r.data)
	return r.from, err
}
