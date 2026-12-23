package talos

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
)

// Proxy exposes the VNC display of a VM on a loopback port, for one viewer at a time.
type Proxy struct {
	Node string
	VM   string
	Addr string

	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	active bool
	err    error
}

// VNC starts a proxy on a free loopback port.
//
// Any local process can connect to that port, so the proxy should be closed when it is not needed.
func (s *Session) VNC(ctx context.Context, node, vm string) (*Proxy, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(OnNode(ctx, node))
	p := &Proxy{Node: node, VM: vm, Addr: ln.Addr().String(), cancel: cancel, done: make(chan struct{})}

	go p.serve(ctx, s.Client.HypervisorService(), ln)

	return p, nil
}

// Close disconnects the viewer and stops listening.
func (p *Proxy) Close() {
	p.cancel()
	<-p.done
}

// Status reports whether a viewer is connected and why the last session failed, if it did.
func (p *Proxy) Status() (connected bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.active, p.err
}

func (p *Proxy) serve(ctx context.Context, hv machine.HypervisorServiceClient, ln net.Listener) {
	defer close(p.done)

	stop := context.AfterFunc(ctx, func() { ln.Close() }) //nolint:errcheck
	defer stop()

	var viewers sync.WaitGroup
	defer viewers.Wait()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		p.mu.Lock()
		busy := p.active
		p.active = true
		p.mu.Unlock()

		if busy {
			conn.Close() //nolint:errcheck

			continue
		}

		viewers.Go(func() {
			err := relayVNC(ctx, hv, p.VM, conn)

			if ctx.Err() != nil {
				err = nil
			}

			p.mu.Lock()
			p.active, p.err = false, err
			p.mu.Unlock()
		})
	}
}

func relayVNC(ctx context.Context, hv machine.HypervisorServiceClient, vm string, conn net.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Closing the connection is what unblocks the read below.
	stop := context.AfterFunc(ctx, func() { conn.Close() }) //nolint:errcheck
	defer stop()
	defer conn.Close() //nolint:errcheck

	stream, err := hv.VNCStream(ctx)
	if err != nil {
		return err
	}

	// A failed Send returns io.EOF; the reason is on the receiving side, which is always read below.
	attach := &machine.VNCRequest{Request: &machine.VNCRequest_Attach{Attach: &machine.VNCAttach{Name: vm}}}
	if err = stream.Send(attach); err != nil && !errors.Is(err, io.EOF) {
		return err
	}

	var viewerClosed bool

	input := make(chan struct{})

	go func() {
		defer close(input)

		buf := make([]byte, 32<<10)

		for {
			n, err := conn.Read(buf)
			if n > 0 {
				data := append([]byte(nil), buf[:n]...)
				if stream.Send(&machine.VNCRequest{Request: &machine.VNCRequest_Data{Data: data}}) != nil {
					return
				}
			}

			if err != nil {
				viewerClosed = true

				cancel()

				return
			}
		}
	}()

	for err == nil || errors.Is(err, io.EOF) {
		var resp *machine.VNCResponse

		if resp, err = stream.Recv(); err != nil {
			break
		}

		_, err = conn.Write(resp.GetData())
	}

	conn.Close() //nolint:errcheck
	cancel()
	<-input

	// Hanging up the viewer cancels the stream; that is a normal end.
	if errors.Is(err, io.EOF) || (viewerClosed && isCancel(err)) {
		return nil
	}

	return err
}
