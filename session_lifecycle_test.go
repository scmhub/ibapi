package ibapi

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func lifecycleReadFrame(conn net.Conn) error {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return err
	}
	_, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(header[:])))
	return err
}

func lifecycleWriteFrame(conn net.Conn, payload string) error {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if _, err := conn.Write(header[:]); err != nil {
		return err
	}
	_, err := io.WriteString(conn, payload)
	return err
}

// Only the initial version negotiation and StartAPI exchange are needed to
// reproduce shutdown. The fixture implements no order or account operations.
func lifecycleGateway(t *testing.T, handshakeReply string) (string, int, <-chan error, <-chan struct{}) {
	t.Helper()
	return lifecycleGatewayUntilClose(t, handshakeReply, nil)
}

func lifecycleGatewayUntilClose(t *testing.T, handshakeReply string, remoteClose <-chan struct{}) (string, int, <-chan error, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	result := make(chan error, 1)
	reached := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer func() { _ = conn.Close() }()
		// Safety net only: normal completion is synchronized by the socket EOF.
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		var prefix [4]byte
		if _, err = io.ReadFull(conn, prefix[:]); err != nil {
			result <- err
			return
		}
		if string(prefix[:]) != "API\x00" {
			result <- io.ErrUnexpectedEOF
			return
		}
		if err = lifecycleReadFrame(conn); err != nil {
			result <- err
			return
		}
		close(reached)
		if handshakeReply == "blocked" {
			_, err = io.Copy(io.Discard, conn)
			result <- err
			return
		}
		if handshakeReply == "" {
			result <- nil
			return
		}
		if err = lifecycleWriteFrame(conn, handshakeReply); err != nil {
			result <- err
			return
		}
		if err = lifecycleReadFrame(conn); err != nil {
			result <- err
			return
		}
		if remoteClose != nil {
			<-remoteClose
			result <- nil
			return
		}
		_, err = io.Copy(io.Discard, conn)
		result <- err
	}()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return host, port, result, reached
}

func TestLifecycleFreshSessionDisposal(t *testing.T) {
	for range 20 {
		host, port, finished, _ := lifecycleGateway(t, "180\x0020261026 09:30:00 EST\x00")
		client := NewEClient(&Wrapper{})
		if err := client.Connect(host, port, 15); err != nil {
			t.Fatal(err)
		}
		if err := client.Disconnect(); err != nil {
			t.Fatal(err)
		}
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
	}
}

func TestLifecycleHandshakeEOFIsError(t *testing.T) {
	host, port, finished, _ := lifecycleGateway(t, "")
	client := NewEClient(&Wrapper{})
	if err := client.Connect(host, port, 15); err == nil {
		t.Error("Connect accepted EOF before server version negotiation")
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleHandshakeCancellationClosesSocket(t *testing.T) {
	host, port, finished, reached := lifecycleGateway(t, "blocked")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := NewEClient(&Wrapper{})
	connected := make(chan error, 1)
	go func() { connected <- client.ConnectContext(ctx, host, port, 15) }()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("client did not reach handshake")
	}
	cancel()
	select {
	case err := <-connected:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("handshake ignored context cancellation")
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleCanceledDial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := NewEClient(&Wrapper{})
	if err := client.ConnectContext(ctx, "127.0.0.1", 1, 15); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestLifecycleReconnectSameClient(t *testing.T) {
	var calls atomic.Int32
	client := NewEClient(&lifecycleWrapper{closed: func() { calls.Add(1) }})
	for i := range 20 {
		host, port, finished, _ := lifecycleGateway(t, fmt.Sprintf("%d\x0020261026 09:30:00 EST\x00", []int{180, MAX_CLIENT_VER}[i%2]))
		if err := client.Connect(host, port, 15); err != nil {
			t.Fatal(err)
		}
		if err := client.Connect(host, port, 15); !errors.Is(err, ALREADY_CONNECTED) {
			t.Errorf("duplicate connect: %v", err)
		}
		client.ReqCurrentTime()
		if err := client.Disconnect(); err != nil {
			t.Fatal(err)
		}
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		if got := calls.Load(); got != int32(i+1) {
			t.Fatalf("after %d sessions got %d close callbacks", i+1, got)
		}
	}
}

type lifecycleWriteFailure struct{}

func (lifecycleWriteFailure) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestLifecycleRequesterWriteFailureDoesNotJoinItself(t *testing.T) {
	client := NewEClient(&Wrapper{}).ready.Load()
	client.writer = bufio.NewWriterSize(lifecycleWriteFailure{}, 1)
	atomic.StoreInt32(&client.conn.isConnected, 1)
	client.setConnState(CONNECTED)
	exited := make(chan struct{})
	client.wg.Add(1)
	go func() { client.request(); close(exited) }()
	client.reqChan <- []byte("request larger than the writer buffer")
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("requester tried to join itself during shutdown")
	}
	if client.ctx.Err() == nil {
		t.Fatal("writer failure did not cancel session")
	}
	if err := client.disconnect(); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleWriteDoesNotReconnectRawTCP(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	conn := &Connection{wrapper: &Wrapper{}}
	addr := listener.Addr().(*net.TCPAddr)
	if err := conn.connectContext(context.Background(), addr.IP.String(), addr.Port); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.disconnect() }()
	peer, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	// Keep the listener available for a redial while forcing the original write to fail.
	original := conn.getConn()
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("must not replay on a raw socket")); err == nil {
		t.Fatal("write failure was hidden")
	}
	if conn.getConn() != original {
		t.Fatal("Write replaced the session socket")
	}

}

type lifecycleWrapper struct {
	Wrapper
	closed func()
}

func (w *lifecycleWrapper) ConnectionClosed() { w.closed() }

func TestLifecycleConcurrentAndReentrantDisconnect(t *testing.T) {
	host, port, finished, _ := lifecycleGateway(t, "180\x0020261026 09:30:00 EST\x00")
	var calls atomic.Int32
	wrapper := &lifecycleWrapper{}
	client := NewEClient(wrapper)
	wrapper.closed = func() {
		calls.Add(1)
		if err := client.Disconnect(); err != nil {
			t.Error(err)
		}
	}
	if err := client.Connect(host, port, 15); err != nil {
		t.Fatal(err)
	}
	var callers sync.WaitGroup
	for range 20 {
		callers.Go(func() {
			if err := client.Disconnect(); err != nil {
				t.Error(err)
			}
		})
	}
	callers.Wait()
	if calls.Load() != 1 {
		t.Fatalf("ConnectionClosed called %d times", calls.Load())
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleRetryAfterFailedHandshake(t *testing.T) {
	var calls atomic.Int32
	client := NewEClient(&lifecycleWrapper{closed: func() { calls.Add(1) }})
	if err := client.Disconnect(); err != nil {
		t.Fatal(err)
	}
	host, port, finished, _ := lifecycleGateway(t, "")
	if err := client.Connect(host, port, 15); !errors.Is(err, io.EOF) {
		t.Fatalf("handshake error: %v", err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("got %d close callbacks before startup", got)
	}
	host, port, finished, _ = lifecycleGateway(t, "180\x0020261026 09:30:00 EST\x00")
	if err := client.Connect(host, port, 15); err != nil {
		t.Fatal(err)
	}
	if err := client.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("got %d callbacks for one established session", got)
	}
}

// Exercise a common wrapper pattern: redial the same EClient from the old
// session's ConnectionClosed callback after the gateway drops the socket.
func TestLifecycleReconnectFromRemoteCloseCallback(t *testing.T) {
	drop := make(chan struct{})
	var closeDrop sync.Once
	defer closeDrop.Do(func() { close(drop) })
	host, port, oldDone, _ := lifecycleGatewayUntilClose(t, "180\x0020261026 09:30:00 EST\x00", drop)
	newHost, newPort, newDone, _ := lifecycleGateway(t, fmt.Sprintf("%d\x0020261026 09:30:00 EST\x00", MAX_CLIENT_VER))
	reconnected := make(chan error, 1)
	var calls atomic.Int32
	wrapper := &lifecycleWrapper{}
	client := NewEClient(wrapper)
	wrapper.closed = func() {
		if calls.Add(1) == 1 {
			reconnected <- client.Connect(newHost, newPort, 15)
		}
	}
	firstCtx := client.Ctx()
	if err := client.Connect(host, port, 15); err != nil {
		t.Fatal(err)
	}
	closeDrop.Do(func() { close(drop) })
	select {
	case err := <-reconnected:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect from ConnectionClosed did not finish")
	}
	if firstCtx.Err() == nil || client.Ctx().Err() != nil || !client.IsConnected() || client.ServerVersion() != MAX_CLIENT_VER {
		t.Fatal("replacement session did not survive old session shutdown")
	}
	if err := client.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	if err := <-newDone; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("close callbacks: %d", calls.Load())
	}
}

func TestLifecycleProtobufSessionDisposal(t *testing.T) {
	reply := fmt.Sprintf("%d\x0020261026 09:30:00 EST\x00", MAX_CLIENT_VER)
	host, port, finished, _ := lifecycleGateway(t, reply)
	client := NewEClient(&Wrapper{})
	if err := client.Connect(host, port, 15); err != nil {
		t.Fatal(err)
	}
	if err := client.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleRejectsIncompleteHandshake(t *testing.T) {
	host, port, finished, _ := lifecycleGateway(t, "180\x00")
	client := NewEClient(&Wrapper{})
	if err := client.Connect(host, port, 15); err == nil {
		t.Fatal("accepted a handshake without a server connection time")
	}
	if err := <-finished; err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
